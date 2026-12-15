package graph

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	_ "modernc.org/sqlite" // pure-Go SQLite: single static binary, air-gap friendly
)

// GenesisHash is the PrevHash of the first event.
const GenesisHash = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

// Object is a node with its current properties.
type Object struct {
	Ref
	Label     string         `json:"label"`
	Props     map[string]any `json:"props"`
	Version   int64          `json:"version"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`
}

// Change is what a writer submits.
type Change struct {
	Object Ref
	Props  map[string]any // full current properties (replaces the previous set unless Merge)
	Merge  bool           // overlay Props on the existing properties instead of replacing them
	Links  []Link         // outgoing links to add (links are facts, never removed)
	Actor  string
	Kind   string // e.g. deployment.succeeded; default "<type>.upserted"
	Key    string // idempotency key; optional
	At     time.Time
}

// Event is one entry of the hash chain.
type Event struct {
	Seq      int64          `json:"seq"`
	At       time.Time      `json:"at"`
	Actor    string         `json:"actor"`
	Kind     string         `json:"kind"`
	Object   Ref            `json:"object"`
	Props    map[string]any `json:"props"`
	Links    []Link         `json:"links,omitempty"`
	Key      string         `json:"key,omitempty"`
	PrevHash string         `json:"prevHash"`
	Hash     string         `json:"hash"`
}

func (e Event) computeHash() (string, error) {
	e.Hash = ""
	raw, err := canonical.Marshal(e)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Store is the SQLite-backed release graph.
type Store struct {
	db     *sql.DB
	schema Schema
	mu     sync.Mutex // single writer keeps the hash chain linear
	now    func() time.Time
}

const ddl = `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
CREATE TABLE IF NOT EXISTS events (
  seq INTEGER PRIMARY KEY, at TEXT NOT NULL, actor TEXT NOT NULL, kind TEXT NOT NULL,
  type TEXT NOT NULL, id TEXT NOT NULL, body TEXT NOT NULL, key TEXT UNIQUE,
  prev_hash TEXT NOT NULL, hash TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS events_obj ON events(type, id);
CREATE TABLE IF NOT EXISTS objects (
  type TEXT NOT NULL, id TEXT NOT NULL, label TEXT NOT NULL, props TEXT NOT NULL, version INTEGER NOT NULL,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY(type, id));
CREATE TABLE IF NOT EXISTS links (
  src_type TEXT NOT NULL, src_id TEXT NOT NULL, rel TEXT NOT NULL, dst_type TEXT NOT NULL, dst_id TEXT NOT NULL,
  seq INTEGER NOT NULL, PRIMARY KEY(src_type, src_id, rel, dst_type, dst_id));
CREATE INDEX IF NOT EXISTS links_dst ON links(dst_type, dst_id);
`

// Open opens (or creates) the graph database at path. Use ":memory:" only
// in tests.
func Open(path string, schema Schema) (*Store, error) {
	if err := schema.Validate(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one connection, serialised
	if _, err := db.Exec(ddl); err != nil {
		db.Close()
		return nil, fmt.Errorf("graph: schema: %w", err)
	}
	return &Store{db: db, schema: schema, now: time.Now}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Schema returns the schema.
func (s *Store) Schema() Schema { return s.schema }

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func parseTS(v string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, v)
	return t
}

func canon(v any) (string, error) {
	raw, err := canonical.Marshal(v)
	return string(raw), err
}

func (s *Store) label(ref Ref, props map[string]any) string {
	if ot, ok := s.schema.Object(ref.Type); ok && ot.Primary != "" {
		if v, ok := props[ot.Primary]; ok && v != nil && fmt.Sprint(v) != "" {
			return fmt.Sprint(v)
		}
	}
	return ref.ID
}

// Apply records a change. It returns the event and applied=true, or
// applied=false when nothing changed (same props, links already present) or
// the idempotency key was already applied. Everything happens in one
// transaction: the event, the object projection and the links.
func (s *Store) Apply(ctx context.Context, c Change) (Event, bool, error) {
	if _, ok := s.schema.Object(c.Object.Type); !ok || c.Object.ID == "" {
		return Event{}, false, fmt.Errorf("%w: object %s", ErrSchema, c.Object)
	}
	for _, l := range c.Links {
		if l.From != c.Object {
			return Event{}, false, fmt.Errorf("%w: link %s must start at %s", ErrSchema, l.From, c.Object)
		}
		if !s.schema.allows(l) || l.To.ID == "" {
			return Event{}, false, fmt.Errorf("%w: link %s -%s-> %s", ErrSchema, l.From, l.Rel, l.To)
		}
	}
	if c.Props == nil {
		c.Props = map[string]any{}
	}
	if c.Kind == "" {
		c.Kind = c.Object.Type + ".upserted"
	}
	if c.At.IsZero() {
		c.At = s.now()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck

	if c.Key != "" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE key = ?`, c.Key).Scan(&n); err != nil {
			return Event{}, false, err
		}
		if n > 0 {
			return Event{}, false, nil
		}
	}
	var oldProps string
	var version int64
	var created string
	err = tx.QueryRowContext(ctx, `SELECT props, version, created_at FROM objects WHERE type=? AND id=?`, c.Object.Type, c.Object.ID).
		Scan(&oldProps, &version, &created)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Event{}, false, err
	}
	if c.Merge && exists {
		merged := map[string]any{}
		_ = json.Unmarshal([]byte(oldProps), &merged)
		for k, v := range c.Props {
			merged[k] = v
		}
		c.Props = merged
	}
	// Normalise props through JSON so comparisons are type-stable.
	props, err := canon(c.Props)
	if err != nil {
		return Event{}, false, err
	}
	var norm map[string]any
	_ = json.Unmarshal([]byte(props), &norm)
	var newLinks []Link
	for _, l := range c.Links {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM links WHERE src_type=? AND src_id=? AND rel=? AND dst_type=? AND dst_id=?`,
			l.From.Type, l.From.ID, l.Rel, l.To.Type, l.To.ID).Scan(&n); err != nil {
			return Event{}, false, err
		}
		if n == 0 && !containsLink(newLinks, l) {
			newLinks = append(newLinks, l)
		}
	}
	if exists && oldProps == props && len(newLinks) == 0 {
		return Event{}, false, nil
	}

	prev := GenesisHash
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT seq, hash FROM events ORDER BY seq DESC LIMIT 1`).Scan(&seq, &prev); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Event{}, false, err
	}
	ev := Event{Seq: seq + 1, At: c.At.UTC(), Actor: c.Actor, Kind: c.Kind, Object: c.Object, Props: norm, Links: newLinks, Key: c.Key, PrevHash: prev}
	if ev.Hash, err = ev.computeHash(); err != nil {
		return Event{}, false, err
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return Event{}, false, err
	}
	var key any
	if c.Key != "" {
		key = c.Key
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(seq, at, actor, kind, type, id, body, key, prev_hash, hash) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		ev.Seq, ts(ev.At), ev.Actor, ev.Kind, c.Object.Type, c.Object.ID, string(body), key, ev.PrevHash, ev.Hash); err != nil {
		return Event{}, false, err
	}
	if !exists {
		created = ts(ev.At)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO objects(type, id, label, props, version, created_at, updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(type, id) DO UPDATE SET label=excluded.label, props=excluded.props, version=excluded.version, updated_at=excluded.updated_at`,
		c.Object.Type, c.Object.ID, s.label(c.Object, norm), props, version+1, created, ts(ev.At)); err != nil {
		return Event{}, false, err
	}
	for _, l := range newLinks {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO links VALUES(?,?,?,?,?,?)`, l.From.Type, l.From.ID, l.Rel, l.To.Type, l.To.ID, ev.Seq); err != nil {
			return Event{}, false, err
		}
		// A link target that is not known yet becomes a placeholder object,
		// filled in when its own change arrives.
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO objects(type, id, label, props, version, created_at, updated_at) VALUES(?,?,?,?,0,?,?)`,
			l.To.Type, l.To.ID, l.To.ID, "{}", ts(ev.At), ts(ev.At)); err != nil {
			return Event{}, false, err
		}
	}
	return ev, true, tx.Commit()
}

func containsLink(ls []Link, l Link) bool {
	for _, x := range ls {
		if x == l {
			return true
		}
	}
	return false
}

func scanObject(sc interface{ Scan(...any) error }) (Object, error) {
	var o Object
	var props, c, u string
	if err := sc.Scan(&o.Type, &o.ID, &o.Label, &props, &o.Version, &c, &u); err != nil {
		return o, err
	}
	o.CreatedAt, o.UpdatedAt = parseTS(c), parseTS(u)
	_ = json.Unmarshal([]byte(props), &o.Props)
	return o, nil
}

const objCols = `type, id, label, props, version, created_at, updated_at`

// Get returns one object.
func (s *Store) Get(ctx context.Context, r Ref) (Object, error) {
	o, err := scanObject(s.db.QueryRowContext(ctx, `SELECT `+objCols+` FROM objects WHERE type=? AND id=?`, r.Type, r.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	return o, err
}

// Query filters List.
type Query struct {
	Type  string            // "" = any type
	Where map[string]string // prop equality (string compare)
	Text  string            // substring of id, label or props (case-insensitive)
	Limit int               // default 100, max 1000
}

// List returns matching objects, most recently updated first.
func (s *Store) List(ctx context.Context, q Query) ([]Object, error) {
	var where []string
	var args []any
	if q.Type != "" {
		where, args = append(where, "type = ?"), append(args, q.Type)
	}
	keys := make([]string, 0, len(q.Where))
	for k := range q.Where {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !propRE.MatchString(k) {
			return nil, fmt.Errorf("graph: invalid property name %q", k)
		}
		where, args = append(where, "CAST(json_extract(props, '$."+k+"') AS TEXT) = ?"), append(args, q.Where[k])
	}
	if q.Text != "" {
		t := "%" + strings.ToLower(q.Text) + "%"
		where, args = append(where, "(lower(id) LIKE ? OR lower(label) LIKE ? OR lower(props) LIKE ?)"), append(args, t, t, t)
	}
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 100
	}
	stmt := `SELECT ` + objCols + ` FROM objects`
	if len(where) > 0 {
		stmt += " WHERE " + strings.Join(where, " AND ")
	}
	stmt += ` ORDER BY updated_at DESC, type, id LIMIT ?`
	rows, err := s.db.QueryContext(ctx, stmt, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Object{}
	for rows.Next() {
		o, err := scanObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

var propRE = regexpMust(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// Links returns every link touching r, outgoing first.
func (s *Store) Links(ctx context.Context, r Ref) ([]Link, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT src_type, src_id, rel, dst_type, dst_id FROM links
		WHERE (src_type=? AND src_id=?) OR (dst_type=? AND dst_id=?) ORDER BY (src_type=? AND src_id=?) DESC, seq`,
		r.Type, r.ID, r.Type, r.ID, r.Type, r.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		var l Link
		if err := rows.Scan(&l.From.Type, &l.From.ID, &l.Rel, &l.To.Type, &l.To.ID); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Subgraph is a set of objects and the links between them.
type Subgraph struct {
	Root    Ref      `json:"root"`
	Objects []Object `json:"objects"`
	Links   []Link   `json:"links"`
}

// Lineage walks links in both directions from root up to depth hops
// (max 6) and at most limit objects.
func (s *Store) Lineage(ctx context.Context, root Ref, depth, limit int) (Subgraph, error) {
	if depth <= 0 || depth > 6 {
		depth = 2
	}
	if limit <= 0 || limit > 500 {
		limit = 150
	}
	if _, err := s.Get(ctx, root); err != nil {
		return Subgraph{}, err
	}
	seen := map[Ref]bool{root: true}
	order := []Ref{root}
	linkSet := map[Link]bool{}
	frontier := []Ref{root}
	for d := 0; d < depth && len(frontier) > 0 && len(order) < limit; d++ {
		var next []Ref
		for _, r := range frontier {
			ls, err := s.Links(ctx, r)
			if err != nil {
				return Subgraph{}, err
			}
			for _, l := range ls {
				other := l.To
				if l.To == r {
					other = l.From
				}
				if !seen[other] {
					if len(order) >= limit {
						continue
					}
					seen[other] = true
					order = append(order, other)
					next = append(next, other)
				}
				linkSet[l] = true
			}
		}
		frontier = next
	}
	g := Subgraph{Root: root, Objects: []Object{}, Links: []Link{}}
	for _, r := range order {
		if o, err := s.Get(ctx, r); err == nil {
			g.Objects = append(g.Objects, o)
		}
	}
	for l := range linkSet {
		if seen[l.From] && seen[l.To] {
			g.Links = append(g.Links, l)
		}
	}
	sort.Slice(g.Links, func(i, j int) bool { return fmt.Sprint(g.Links[i]) < fmt.Sprint(g.Links[j]) })
	return g, nil
}

// History returns the events of one object, oldest first.
func (s *Store) History(ctx context.Context, r Ref) ([]Event, error) {
	return s.events(ctx, `WHERE type=? AND id=? ORDER BY seq`, r.Type, r.ID)
}

// Recent returns the latest n events, newest first.
func (s *Store) Recent(ctx context.Context, n int) ([]Event, error) {
	if n <= 0 || n > 500 {
		n = 50
	}
	return s.events(ctx, `ORDER BY seq DESC LIMIT ?`, n)
}

func (s *Store) events(ctx context.Context, tail string, args ...any) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT body FROM events `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var e Event
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Verify walks the whole event chain and checks every hash and link.
func (s *Store) Verify(ctx context.Context) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, body, prev_hash, hash FROM events ORDER BY seq`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	prev, want := GenesisHash, int64(1)
	for rows.Next() {
		var seq int64
		var body, ph, h string
		if err := rows.Scan(&seq, &body, &ph, &h); err != nil {
			return 0, err
		}
		var e Event
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			return seq, fmt.Errorf("graph: event %d: %w", seq, err)
		}
		got, err := e.computeHash()
		switch {
		case err != nil:
			return seq, err
		case seq != want || e.Seq != seq:
			return seq, fmt.Errorf("graph: event %d: sequence gap (want %d)", seq, want)
		case ph != prev || e.PrevHash != prev:
			return seq, fmt.Errorf("graph: event %d: chain broken", seq)
		case got != h || e.Hash != h:
			return seq, fmt.Errorf("graph: event %d: content does not match its hash", seq)
		}
		prev, want = h, want+1
	}
	return want - 1, rows.Err()
}

// Count is objects per type.
type Count struct {
	Type  string `json:"type"`
	Title string `json:"title"`
	N     int    `json:"n"`
}

// Counts returns the number of objects of every schema type.
func (s *Store) Counts(ctx context.Context) ([]Count, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT type, COUNT(*) FROM objects WHERE version > 0 GROUP BY type`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]int{}
	for rows.Next() {
		var t string
		var n int
		if err := rows.Scan(&t, &n); err != nil {
			return nil, err
		}
		m[t] = n
	}
	out := []Count{}
	for _, o := range s.schema.Objects {
		out = append(out, Count{Type: o.Name, Title: o.Title, N: m[o.Name]})
	}
	return out, rows.Err()
}

// Rebuild recreates the object and link projections from the event chain
// (after verifying it), e.g. after restoring a backup of the events table.
func (s *Store) Rebuild(ctx context.Context) error {
	if _, err := s.Verify(ctx); err != nil {
		return err
	}
	evs, err := s.events(ctx, `ORDER BY seq`)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `DELETE FROM objects; DELETE FROM links;`); err != nil {
		return err
	}
	versions := map[Ref]int64{}
	created := map[Ref]string{}
	for _, e := range evs {
		props, _ := canon(e.Props)
		versions[e.Object]++
		if _, ok := created[e.Object]; !ok {
			created[e.Object] = ts(e.At)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO objects VALUES(?,?,?,?,?,?,?) ON CONFLICT(type,id) DO UPDATE SET
			label=excluded.label, props=excluded.props, version=excluded.version, updated_at=excluded.updated_at`,
			e.Object.Type, e.Object.ID, s.label(e.Object, e.Props), props, versions[e.Object], created[e.Object], ts(e.At)); err != nil {
			return err
		}
		for _, l := range e.Links {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO links VALUES(?,?,?,?,?,?)`, l.From.Type, l.From.ID, l.Rel, l.To.Type, l.To.ID, e.Seq); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO objects VALUES(?,?,?,?,0,?,?)`, l.To.Type, l.To.ID, l.To.ID, "{}", ts(e.At), ts(e.At)); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
