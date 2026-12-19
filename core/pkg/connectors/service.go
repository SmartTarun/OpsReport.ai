package connectors

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/secretbox"
)

const (
	DefaultRows = 100
	MaxRows     = 1000
	// MaxQueryBytes bounds the query text.
	MaxQueryBytes = 32 << 10

	// TileRows is how many rows a dashboard tile shows.
	TileRows = 200
	// MaxNotes bounds a connection's business notes.
	MaxNotes = 8 << 10
	maxTiles = 24

	maxSetting    = 16 << 10
	maxSessions   = 8
	browseTimeout = 15 * time.Second
	queryTimeout  = 30 * time.Second
)

// Connection is a saved data source. Settings never holds secrets on the way
// out; SecretsSet names the ones that are stored.
type Connection struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Settings   Settings  `json:"settings"`
	SecretsSet []string  `json:"secretsSet"`
	CreatedBy  string    `json:"createdBy"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
	LastCheck  *Check    `json:"lastCheck,omitempty"`
	// Notes explain the data in business terms ("revenue excludes returned
	// orders"). They go into the assistant's prompt.
	Notes string `json:"notes"`
	Tiles []Tile `json:"tiles"` // the connection's dashboard
}

// Tile is one saved query on a connection's dashboard.
type Tile struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Query     string    `json:"query"`
	Chart     string    `json:"chart"` // one of Charts
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

// Charts are the ways a tile can show its rows: a table, one number (the
// first value), or bars or a line (labels in the first column, numbers in
// the others).
var Charts = []string{"table", "number", "bar", "line"}

// Catalog is everything a connection's role can read, for the assistant.
type Catalog struct {
	Kind   Kind           `json:"kind"`
	Notes  string         `json:"notes"`
	Tables []CatalogTable `json:"tables"`
	More   bool           `json:"more"` // tables were left out
}

// CatalogTable is a readable table with its columns.
type CatalogTable struct {
	Table
	Columns []Column `json:"columns"`
}

const maxCatalogTables = 80

// Check is the outcome of a connection test.
type Check struct {
	At     time.Time   `json:"at"`
	OK     bool        `json:"ok"`
	Error  string      `json:"error,omitempty"`
	Server *ServerInfo `json:"server,omitempty"`
}

type stored struct {
	Connection
	Sealed map[string]string `json:"sealed"`
}

// Service stores connections and runs requests against them.
type Service struct {
	dir   string
	box   *secretbox.Box
	kinds map[string]Connector
	audit *journal.Journal
	slots chan struct{}

	mu sync.Mutex
	m  map[string]*stored // entries are replaced, never changed in place
}

// Open loads the connections under dir. Adding a data source type means
// passing one more Connector.
func Open(dir string, box *secretbox.Box, cs ...Connector) (*Service, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Service{dir: dir, box: box, kinds: map[string]Connector{}, slots: make(chan struct{}, maxSessions), m: map[string]*stored{}}
	for _, c := range cs {
		s.kinds[c.Kind().ID] = c
	}
	raw, err := os.ReadFile(s.path())
	if err == nil {
		err = json.Unmarshal(raw, &s.m)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("connections: %w", err)
	}
	s.audit, err = journal.Open(filepath.Join(dir, "audit.jsonl"))
	return s, err
}

func (s *Service) path() string { return filepath.Join(s.dir, "connections.json") }

// saveLocked writes m and makes it current only once it is on disk.
func (s *Service) saveLocked(m map[string]*stored) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.path()+".tmp", raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(s.path()+".tmp", s.path()); err != nil {
		return err
	}
	s.m = m
	return nil
}

func (s *Service) record(kind, actor, id string, detail map[string]string) error {
	d := map[string]string{"actor": actor, "connection": id}
	maps.Copy(d, detail)
	if _, err := s.audit.Append(journal.Entry{Kind: journal.Kind("connection." + kind), Detail: d}); err != nil {
		return fmt.Errorf("audit trail: %w", err)
	}
	return nil
}

// Kinds lists the available connectors.
func (s *Service) Kinds() []Kind {
	out := []Kind{}
	for _, c := range s.kinds {
		out = append(out, c.Kind())
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Title < out[b].Title })
	return out
}

func (c Connection) clone() Connection {
	c.Settings = maps.Clone(c.Settings)
	c.SecretsSet = slices.Clone(c.SecretsSet)
	c.Tiles = append([]Tile{}, c.Tiles...)
	return c
}

// List returns the connections by name.
func (s *Service) List() []Connection {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Connection{}
	for _, c := range s.m {
		out = append(out, c.clone())
	}
	sort.Slice(out, func(a, b int) bool { return strings.ToLower(out[a].Name) < strings.ToLower(out[b].Name) })
	return out
}

func (s *Service) find(id string) (*stored, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.m[id]; ok {
		return c, nil
	}
	return nil, ErrNotFound
}

// Get returns one connection.
func (s *Service) Get(id string) (Connection, bool) {
	c, err := s.find(id)
	if err != nil {
		return Connection{}, false
	}
	return c.clone(), true
}

// resolve checks in against its connector and splits it into plain settings
// and secrets. Secrets left blank are taken from old, but only while every
// plain setting is unchanged: otherwise anyone allowed to edit a connection
// could send its saved password to a server of their choice.
func (s *Service) resolve(in Connection, old *stored) (c Connector, plain, secrets Settings, err error) {
	c, ok := s.kinds[in.Kind]
	if !ok {
		return nil, nil, nil, Invalid("unknown connector %q", in.Kind)
	}
	plain, secrets = Settings{}, Settings{}
	missing, known := "", map[string]bool{}
	for _, f := range c.Kind().Fields {
		known[f.Name] = true
		v := in.Settings[f.Name]
		if len(v) > maxSetting || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return nil, nil, nil, Invalid("%s is too long or is not text", f.Label)
		}
		if f.Secret {
			if v != "" {
				secrets[f.Name] = v
			} else if f.Required || (old != nil && old.Sealed[f.Name] != "") {
				missing = f.Label
			}
			continue
		}
		if v = strings.TrimSpace(v); v == "" {
			v = f.Default
		}
		if v == "" && f.Required {
			return nil, nil, nil, Invalid("%s is required", f.Label)
		}
		if len(f.Options) > 0 && !slices.Contains(f.Options, v) {
			return nil, nil, nil, Invalid("%s must be one of %s", f.Label, strings.Join(f.Options, ", "))
		}
		if v != "" {
			plain[f.Name] = v
		}
	}
	for k := range in.Settings {
		if !known[k] {
			return nil, nil, nil, Invalid("unknown setting %q", k)
		}
	}
	if missing != "" {
		if old == nil {
			return nil, nil, nil, Invalid("%s is required", missing)
		}
		if !maps.Equal(plain, old.Settings) {
			return nil, nil, nil, Invalid("enter the %s again: a saved secret is only used with the settings it was saved with", strings.ToLower(missing))
		}
		saved, err := s.unseal(old)
		if err != nil {
			return nil, nil, nil, err
		}
		secrets = merge(saved, secrets)
	}
	return c, plain, secrets, c.Validate(merge(plain, secrets))
}

func merge(a, b Settings) Settings {
	out := Settings{}
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

func (s *Service) unseal(c *stored) (Settings, error) {
	out := Settings{}
	for k, v := range c.Sealed {
		p, err := s.box.Open(c.ID+"/"+k, v)
		if err != nil {
			return nil, Invalid("the saved %s cannot be read with this server's secrets key (was OPRELEASE_SECRETS_KEY changed?); edit the connection and enter it again", k)
		}
		out[k] = p
	}
	return out, nil
}

func (s *Service) seal(c *stored, secrets Settings) error {
	c.Sealed, c.SecretsSet = map[string]string{}, []string{}
	for k, v := range secrets {
		e, err := s.box.Seal(c.ID+"/"+k, v)
		if err != nil {
			return err
		}
		c.Sealed[k] = e
		c.SecretsSet = append(c.SecretsSet, k)
	}
	sort.Strings(c.SecretsSet)
	return nil
}

func (s *Service) checkNameLocked(id, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 || !utf8.ValidString(name) {
		return "", Invalid("Name is required, up to 80 characters")
	}
	for _, c := range s.m {
		if c.ID != id && strings.EqualFold(c.Name, name) {
			return "", Invalid("a connection named %q already exists", c.Name)
		}
	}
	return name, nil
}

// Create saves a connection. It does not connect.
func (s *Service) Create(in Connection, by string) (Connection, error) {
	_, plain, secrets, err := s.resolve(in, nil)
	if err != nil {
		return Connection{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	name, err := s.checkNameLocked("", in.Name)
	if err != nil {
		return Connection{}, err
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return Connection{}, err
	}
	now := time.Now().UTC()
	c := &stored{Connection: Connection{ID: "db-" + hex.EncodeToString(b), Name: name, Kind: in.Kind, Settings: plain,
		CreatedBy: by, CreatedAt: now, UpdatedAt: now}}
	return s.commitLocked(c, secrets, "created", by)
}

// Update replaces the name and settings. Blank secrets keep their value as
// long as nothing else about the target changes.
func (s *Service) Update(id string, in Connection, by string) (Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.m[id]
	if !ok {
		return Connection{}, ErrNotFound
	}
	in.Kind = old.Kind
	_, plain, secrets, err := s.resolve(in, old)
	if err != nil {
		return Connection{}, err
	}
	name, err := s.checkNameLocked(id, in.Name)
	if err != nil {
		return Connection{}, err
	}
	c := &stored{Connection: old.clone()}
	if !maps.Equal(plain, old.Settings) {
		c.LastCheck = nil
	}
	c.Name, c.Settings, c.UpdatedAt = name, plain, time.Now().UTC()
	return s.commitLocked(c, secrets, "updated", by)
}

func (s *Service) commitLocked(c *stored, secrets Settings, kind, by string) (Connection, error) {
	if err := s.seal(c, secrets); err != nil {
		return Connection{}, err
	}
	if err := s.record(kind, by, c.ID, map[string]string{"name": c.Name, "kind": c.Kind}); err != nil {
		return Connection{}, err
	}
	m := maps.Clone(s.m)
	m[c.ID] = c
	if err := s.saveLocked(m); err != nil {
		return Connection{}, err
	}
	return c.clone(), nil
}

// Delete removes a connection and its secrets. Deleting a missing one is not
// an error.
func (s *Service) Delete(id, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.m[id]; !ok {
		return nil
	}
	if err := s.record("deleted", by, id, nil); err != nil {
		return err
	}
	m := maps.Clone(s.m)
	delete(m, id)
	return s.saveLocked(m)
}

// session opens a connection, runs fn and closes it. Errors of the data
// source come back as ErrDatabase with any secret removed.
func (s *Service) session(ctx context.Context, c Connector, plain, secrets Settings, timeout time.Duration, fn func(context.Context, Session) error) error {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sess, err := c.Open(ctx, merge(plain, secrets))
	if err == nil {
		err = fn(ctx, sess)
		_ = sess.Close()
	}
	if err == nil {
		return nil
	}
	class, msg := ErrDatabase, err.Error()
	for _, e := range []error{ErrInvalid, ErrNotFound} {
		if errors.Is(err, e) {
			class = e
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		msg = fmt.Sprintf("no answer within %s", timeout)
	}
	for _, v := range secrets {
		msg = strings.ReplaceAll(msg, v, "***")
	}
	return textError{class, msg}
}

func (s *Service) saved(ctx context.Context, id string, timeout time.Duration, fn func(context.Context, Session) error) error {
	c, err := s.find(id)
	if err != nil {
		return err
	}
	k, ok := s.kinds[c.Kind]
	if !ok {
		return Invalid("this server has no %q connector", c.Kind)
	}
	secrets, err := s.unseal(c)
	if err != nil {
		return err
	}
	return s.session(ctx, k, c.Settings, secrets, timeout, fn)
}

// TestDraft tests settings that are not saved. With id, blank secrets come
// from that connection under the same rule as Update.
func (s *Service) TestDraft(ctx context.Context, id string, in Connection, by string) (ServerInfo, error) {
	var old *stored
	if id != "" {
		var err error
		if old, err = s.find(id); err != nil {
			return ServerInfo{}, err
		}
		in.Kind = old.Kind
	}
	c, plain, secrets, err := s.resolve(in, old)
	if err != nil {
		return ServerInfo{}, err
	}
	if err := s.record("draft_tested", by, id, map[string]string{"kind": in.Kind}); err != nil {
		return ServerInfo{}, err
	}
	var info ServerInfo
	err = s.session(ctx, c, plain, secrets, browseTimeout, func(ctx context.Context, sess Session) (err error) {
		info, err = sess.Check(ctx)
		return err
	})
	return info, err
}

// Test connects, signs in and stores the outcome on the connection.
func (s *Service) Test(ctx context.Context, id, by string) (ServerInfo, error) {
	var info ServerInfo
	err := s.saved(ctx, id, browseTimeout, func(ctx context.Context, sess Session) (err error) {
		info, err = sess.Check(ctx)
		return err
	})
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrBusy) {
		return info, err
	}
	ck := &Check{At: time.Now().UTC(), OK: err == nil}
	if err != nil {
		ck.Error = err.Error()
	} else {
		ck.Server = &info
	}
	if aerr := s.record("tested", by, id, map[string]string{"ok": fmt.Sprint(ck.OK)}); aerr != nil {
		return info, errors.Join(err, aerr)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.m[id]; ok {
		n := *c
		n.LastCheck = ck
		m := maps.Clone(s.m)
		m[id] = &n
		if serr := s.saveLocked(m); serr != nil {
			return info, errors.Join(err, serr)
		}
	}
	return info, err
}

// Schemas lists the schemas of a connection.
func (s *Service) Schemas(ctx context.Context, id string) ([]Schema, error) {
	out := []Schema{}
	err := s.saved(ctx, id, browseTimeout, func(ctx context.Context, sess Session) error {
		l, err := sess.Schemas(ctx)
		out = append(out, l...)
		return err
	})
	return out, err
}

// Tables lists the tables of a schema.
func (s *Service) Tables(ctx context.Context, id, schema string) ([]Table, error) {
	out := []Table{}
	err := s.saved(ctx, id, browseTimeout, func(ctx context.Context, sess Session) error {
		l, err := sess.Tables(ctx, schema)
		out = append(out, l...)
		return err
	})
	return out, err
}

// Columns lists the columns of a table.
func (s *Service) Columns(ctx context.Context, id, schema, table string) ([]Column, error) {
	out := []Column{}
	err := s.saved(ctx, id, browseTimeout, func(ctx context.Context, sess Session) error {
		l, err := sess.Columns(ctx, schema, table)
		out = append(out, l...)
		return err
	})
	return out, err
}

// Query runs one read-only query. The audit trail gets who, where and the
// digest of the query; not its text, which often contains customer data.
func (s *Service) Query(ctx context.Context, id, query string, maxRows int, by string) (Result, error) {
	return s.query(ctx, id, query, maxRows, by, nil)
}

// QueryWith is Query with extra audit detail, such as who wrote the query
// ("via": "assistant"). Detail never replaces the query digest.
func (s *Service) QueryWith(ctx context.Context, id, query string, maxRows int, by string, detail map[string]string) (Result, error) {
	return s.query(ctx, id, query, maxRows, by, detail)
}

func (s *Service) query(ctx context.Context, id, query string, maxRows int, by string, detail map[string]string) (Result, error) {
	if strings.TrimSpace(query) == "" {
		return Result{}, Invalid("write a query first")
	}
	if len(query) > MaxQueryBytes || !utf8.ValidString(query) || strings.ContainsRune(query, 0) {
		return Result{}, Invalid("the query must be text of at most %d KB", MaxQueryBytes>>10)
	}
	if maxRows <= 0 {
		maxRows = DefaultRows
	}
	maxRows = min(maxRows, MaxRows)
	if _, err := s.find(id); err != nil {
		return Result{}, err
	}
	sum := sha256.Sum256([]byte(query))
	d := maps.Clone(detail)
	if d == nil {
		d = map[string]string{}
	}
	d["queryDigest"] = "sha256:" + hex.EncodeToString(sum[:])
	if err := s.record("queried", by, id, d); err != nil {
		return Result{}, err
	}
	var res Result
	err := s.saved(ctx, id, queryTimeout, func(ctx context.Context, sess Session) (err error) {
		start := time.Now()
		res, err = sess.Query(ctx, query, maxRows)
		res.ElapsedMS = time.Since(start).Milliseconds()
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

// change applies fn to a copy of connection id and saves it.
func (s *Service) change(id, kind, by string, detail map[string]string, fn func(*stored) error) (Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.m[id]
	if !ok {
		return Connection{}, ErrNotFound
	}
	c := &stored{Connection: old.clone(), Sealed: old.Sealed}
	if err := fn(c); err != nil {
		return Connection{}, err
	}
	if err := s.record(kind, by, id, detail); err != nil {
		return Connection{}, err
	}
	m := maps.Clone(s.m)
	m[id] = c
	if err := s.saveLocked(m); err != nil {
		return Connection{}, err
	}
	return c.clone(), nil
}

// SetNotes replaces a connection's business notes.
func (s *Service) SetNotes(id, notes, by string) (Connection, error) {
	notes = strings.TrimSpace(notes)
	if len(notes) > MaxNotes || !utf8.ValidString(notes) || strings.ContainsRune(notes, 0) {
		return Connection{}, Invalid("notes must be text of at most %d KB", MaxNotes>>10)
	}
	return s.change(id, "notes_changed", by, nil, func(c *stored) error {
		c.Notes = notes
		return nil
	})
}

// AddTile adds a saved query to a connection's dashboard. It does not run it.
func (s *Service) AddTile(id string, t Tile, by string) (Tile, error) {
	t.Title, t.Query = strings.TrimSpace(t.Title), strings.TrimSpace(t.Query)
	switch {
	case t.Title == "" || len(t.Title) > 80 || !utf8.ValidString(t.Title):
		return Tile{}, Invalid("a tile needs a title of up to 80 characters")
	case t.Query == "" || len(t.Query) > MaxQueryBytes || !utf8.ValidString(t.Query) || strings.ContainsRune(t.Query, 0):
		return Tile{}, Invalid("a tile needs a query of at most %d KB", MaxQueryBytes>>10)
	case !slices.Contains(Charts, t.Chart):
		return Tile{}, Invalid("chart must be one of %s", strings.Join(Charts, ", "))
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return Tile{}, err
	}
	t.ID, t.CreatedBy, t.CreatedAt = "tile-"+hex.EncodeToString(b), by, time.Now().UTC()
	_, err := s.change(id, "tile_added", by, map[string]string{"tile": t.ID}, func(c *stored) error {
		if len(c.Tiles) >= maxTiles {
			return Invalid("a dashboard holds at most %d tiles", maxTiles)
		}
		c.Tiles = append(c.Tiles, t)
		return nil
	})
	if err != nil {
		return Tile{}, err
	}
	return t, nil
}

// DeleteTile removes a tile. Removing a missing tile is not an error.
func (s *Service) DeleteTile(id, tile, by string) error {
	c, err := s.find(id)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(c.Tiles, func(t Tile) bool { return t.ID == tile }) {
		return nil
	}
	_, err = s.change(id, "tile_removed", by, map[string]string{"tile": tile}, func(c *stored) error {
		c.Tiles = slices.DeleteFunc(c.Tiles, func(t Tile) bool { return t.ID == tile })
		return nil
	})
	return err
}

// RunTile runs a tile's query, audited like any other.
func (s *Service) RunTile(ctx context.Context, id, tile, by string) (Result, error) {
	c, err := s.find(id)
	if err != nil {
		return Result{}, err
	}
	i := slices.IndexFunc(c.Tiles, func(t Tile) bool { return t.ID == tile })
	if i < 0 {
		return Result{}, ErrNotFound
	}
	return s.query(ctx, id, c.Tiles[i].Query, TileRows, by, map[string]string{"tile": tile})
}

// Catalog lists the readable tables and their columns in one session.
func (s *Service) Catalog(ctx context.Context, id string) (Catalog, error) {
	c, err := s.find(id)
	if err != nil {
		return Catalog{}, err
	}
	out := Catalog{Notes: c.Notes, Tables: []CatalogTable{}}
	if k, ok := s.kinds[c.Kind]; ok {
		out.Kind = k.Kind()
	}
	err = s.saved(ctx, id, browseTimeout, func(ctx context.Context, sess Session) error {
		schemas, err := sess.Schemas(ctx)
		if err != nil {
			return err
		}
		for _, sc := range schemas {
			tables, err := sess.Tables(ctx, sc.Name)
			if err != nil {
				return err
			}
			for _, t := range tables {
				if !t.Readable {
					continue
				}
				if len(out.Tables) == maxCatalogTables {
					out.More = true
					return nil
				}
				cols, err := sess.Columns(ctx, t.Schema, t.Name)
				if err != nil && !errors.Is(err, ErrNotFound) {
					return err
				}
				out.Tables = append(out.Tables, CatalogTable{Table: t, Columns: cols})
			}
		}
		return nil
	})
	return out, err
}
