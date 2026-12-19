package connectors

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/secretbox"
)

// fake is a second, non-SQL connector: it proves the service knows nothing
// about Postgres and records what reaches a driver.
type fake struct {
	opened []Settings
	err    error
	closed int
}

func (f *fake) Kind() Kind {
	return Kind{ID: "fake", Title: "Fake", Language: "json", Fields: []Field{
		{Name: "host", Label: "Host", Required: true}, {Name: "mode", Label: "Mode", Default: "safe", Options: []string{"safe", "fast"}},
		{Name: "password", Label: "Password", Secret: true, Required: true}}}
}
func (f *fake) Validate(s Settings) error {
	if strings.Contains(s["host"], " ") {
		return Invalid("host must not contain spaces")
	}
	return nil
}
func (f *fake) Open(_ context.Context, s Settings) (Session, error) {
	f.opened = append(f.opened, s)
	if f.err != nil {
		return nil, f.err
	}
	return &fakeSession{f}, nil
}

type fakeSession struct{ f *fake }

func (s *fakeSession) Check(context.Context) (ServerInfo, error) {
	return ServerInfo{Version: "Fake 1", User: "reader", Warnings: []string{"careful"}}, nil
}
func (s *fakeSession) Schemas(context.Context) ([]Schema, error) {
	return []Schema{{Name: "sales", Tables: 1}}, nil
}
func (s *fakeSession) Tables(_ context.Context, schema string) ([]Table, error) {
	return []Table{{Schema: schema, Name: "orders", Readable: true}, {Schema: schema, Name: "secrets"}}, nil
}
func (s *fakeSession) Columns(_ context.Context, _, table string) ([]Column, error) {
	if table != "orders" {
		return nil, ErrNotFound
	}
	return []Column{{Name: "id", Type: "bigint", Key: true}, {Name: "region", Type: "text", Comment: "sales region"}}, nil
}
func (s *fakeSession) Query(_ context.Context, q string, max int) (Result, error) {
	return Result{Rows: make([][]*string, max)}, nil
}
func (s *fakeSession) Close() error { s.f.closed++; return nil }

func open(t *testing.T, dir string, f *fake) *Service {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{7}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, box, f)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func acme() Connection {
	return Connection{Name: "Acme orders", Kind: "fake", Settings: Settings{"host": "db.acme.example", "password": "s3cret-pw"}}
}

func TestCreate_SealsSecretsAndSurvivesRestart(t *testing.T) {
	dir, f := t.TempDir(), &fake{}
	s := open(t, dir, f)
	c, err := s.Create(acme(), "tarun")
	if err != nil {
		t.Fatal(err)
	}
	if c.Settings["password"] != "" || c.Settings["mode"] != "safe" || len(c.SecretsSet) != 1 || c.CreatedBy != "tarun" {
		t.Fatalf("%+v", c)
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			if raw, _ := os.ReadFile(p); bytes.Contains(raw, []byte("s3cret-pw")) {
				t.Errorf("%s holds the password in clear text", p)
			}
		}
		return nil
	})
	s = open(t, dir, f)
	if got, _ := s.Get(c.ID); got.Name != "Acme orders" || len(s.List()) != 1 {
		t.Fatalf("%+v", got)
	}
	if _, err := s.Test(context.Background(), c.ID, "tarun"); err != nil {
		t.Fatal(err)
	}
	if f.opened[0]["password"] != "s3cret-pw" || f.closed != 1 {
		t.Fatalf("driver got %v, closed %d", f.opened, f.closed)
	}
	if got, _ := s.Get(c.ID); got.LastCheck == nil || !got.LastCheck.OK || got.LastCheck.Server.Version != "Fake 1" {
		t.Fatalf("%+v", got.LastCheck)
	}
}

func TestCreate_Validates(t *testing.T) {
	s := open(t, t.TempDir(), &fake{})
	for name, mut := range map[string]func(*Connection){
		"no name":         func(c *Connection) { c.Name = " " },
		"unknown kind":    func(c *Connection) { c.Kind = "oracle" },
		"missing host":    func(c *Connection) { delete(c.Settings, "host") },
		"missing secret":  func(c *Connection) { delete(c.Settings, "password") },
		"unknown setting": func(c *Connection) { c.Settings["x"] = "1" },
		"bad option":      func(c *Connection) { c.Settings["mode"] = "yolo" },
		"driver check":    func(c *Connection) { c.Settings["host"] = "a b" },
	} {
		c := acme()
		mut(&c)
		if _, err := s.Create(c, "tarun"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Create(acme(), "tarun"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(acme(), "tarun"); !errors.Is(err, ErrInvalid) {
		t.Errorf("duplicate name: %v", err)
	}
}

// Anyone who could point a saved password at another host could steal it.
func TestUpdate_ChangingTheTargetNeedsTheSecretAgain(t *testing.T) {
	f := &fake{}
	s := open(t, t.TempDir(), f)
	c, _ := s.Create(acme(), "tarun")

	renamed, err := s.Update(c.ID, Connection{Name: "Acme orders (prod)", Settings: Settings{"host": "db.acme.example"}}, "alice")
	if err != nil || renamed.Name != "Acme orders (prod)" {
		t.Fatalf("rename: %v", err)
	}
	moved := Connection{Name: "Acme", Settings: Settings{"host": "evil.example"}}
	if _, err := s.Update(c.ID, moved, "mallory"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("redirected saved password: %v", err)
	}
	if _, err := s.TestDraft(context.Background(), c.ID, Connection{Kind: "fake", Settings: moved.Settings}, "mallory"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("redirected saved password through a test: %v", err)
	}
	if len(f.opened) != 0 {
		t.Fatal("driver was called")
	}
	moved.Settings["password"] = "new-pw"
	if _, err := s.Update(c.ID, moved, "tarun"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Schemas(context.Background(), c.ID); err != nil || f.opened[0]["password"] != "new-pw" || f.opened[0]["host"] != "evil.example" {
		t.Fatalf("%v %v", err, f.opened)
	}
}

func TestErrorsNeverCarryTheSecret(t *testing.T) {
	f := &fake{err: errors.New("dial reader:s3cret-pw@db failed")}
	s := open(t, t.TempDir(), f)
	c, _ := s.Create(acme(), "tarun")
	_, err := s.Test(context.Background(), c.ID, "tarun")
	if !errors.Is(err, ErrDatabase) || strings.Contains(err.Error(), "s3cret-pw") {
		t.Fatalf("%v", err)
	}
	got, _ := s.Get(c.ID)
	if got.LastCheck == nil || got.LastCheck.OK || strings.Contains(got.LastCheck.Error, "s3cret-pw") {
		t.Fatalf("%+v", got.LastCheck)
	}
}

func TestQuery_AuditedWithoutItsTextAndCapped(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, &fake{})
	c, _ := s.Create(acme(), "tarun")
	r, err := s.Query(context.Background(), c.ID, "find jane@acme.example", 1<<30, "alice")
	if err != nil || len(r.Rows) != MaxRows {
		t.Fatalf("%d %v", len(r.Rows), err)
	}
	if r, _ = s.Query(context.Background(), c.ID, "find", 0, "alice"); len(r.Rows) != DefaultRows {
		t.Fatalf("default rows %d", len(r.Rows))
	}
	if _, err := s.Query(context.Background(), c.ID, "  ", 1, "alice"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty query: %v", err)
	}
	es, err := journal.ReadAll(filepath.Join(dir, "audit.jsonl"))
	if err != nil || journal.Verify(filepath.Join(dir, "audit.jsonl")) != nil {
		t.Fatal(err)
	}
	e := es[1]
	if e.Kind != "connection.queried" || e.Detail["actor"] != "alice" || !strings.HasPrefix(e.Detail["queryDigest"], "sha256:") {
		t.Fatalf("%+v", e)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "audit.jsonl")); bytes.Contains(raw, []byte("jane@")) {
		t.Fatal("audit trail holds query text, which can contain customer data")
	}
}

// A query that cannot be audited must not run.
func TestQuery_FailsClosedWithoutAudit(t *testing.T) {
	dir, f := t.TempDir(), &fake{}
	s := open(t, dir, f)
	c, _ := s.Create(acme(), "tarun")
	if err := os.Remove(filepath.Join(dir, "audit.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Query(context.Background(), c.ID, "find", 1, "alice"); err == nil || len(f.opened) != 0 {
		t.Fatalf("ran unaudited: %v", err)
	}
}

func TestDelete_IsIdempotent(t *testing.T) {
	s := open(t, t.TempDir(), &fake{})
	c, _ := s.Create(acme(), "tarun")
	for i := 0; i < 2; i++ {
		if err := s.Delete(c.ID, "tarun"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Schemas(context.Background(), c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestNotesAndTiles_PersistAndRunAudited(t *testing.T) {
	dir, f := t.TempDir(), &fake{}
	s := open(t, dir, f)
	c, _ := s.Create(acme(), "tarun")
	if _, err := s.SetNotes(c.ID, "Revenue excludes returned orders.", "maya"); err != nil {
		t.Fatal(err)
	}
	tile, err := s.AddTile(c.ID, Tile{Title: "Orders by region", Query: "find", Chart: "bar"}, "maya")
	if err != nil || tile.ID == "" || tile.CreatedBy != "maya" {
		t.Fatalf("%+v %v", tile, err)
	}
	for name, bad := range map[string]Tile{
		"no title": {Query: "q", Chart: "bar"}, "no query": {Title: "t", Chart: "bar"}, "unknown chart": {Title: "t", Query: "q", Chart: "pie3d"},
	} {
		if _, err := s.AddTile(c.ID, bad, "maya"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s = open(t, dir, f)
	got, _ := s.Get(c.ID)
	if got.Notes != "Revenue excludes returned orders." || len(got.Tiles) != 1 || got.Tiles[0].Chart != "bar" {
		t.Fatalf("%+v", got)
	}
	r, err := s.RunTile(context.Background(), c.ID, tile.ID, "maya")
	if err != nil || len(r.Rows) != TileRows {
		t.Fatalf("%d %v", len(r.Rows), err)
	}
	es, _ := journal.ReadAll(filepath.Join(dir, "audit.jsonl"))
	if last := es[len(es)-1]; last.Kind != "connection.queried" || last.Detail["tile"] != tile.ID || last.Detail["actor"] != "maya" {
		t.Fatalf("%+v", last)
	}
	// Changing the target keeps the dashboard: it belongs to the connection.
	for i := 0; i < 2; i++ {
		if err := s.DeleteTile(c.ID, tile.ID, "maya"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RunTile(context.Background(), c.ID, tile.ID, "maya"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := s.SetNotes(c.ID, strings.Repeat("x", MaxNotes+1), "maya"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long notes: %v", err)
	}
}

func TestCatalog_ReadsEverythingInOneSession(t *testing.T) {
	f := &fake{}
	s := open(t, t.TempDir(), f)
	c, _ := s.Create(acme(), "tarun")
	cat, err := s.Catalog(context.Background(), c.ID)
	if err != nil || len(f.opened) != 1 || len(cat.Tables) != 1 || cat.Tables[0].Name != "orders" || len(cat.Tables[0].Columns) != 2 || cat.Kind.ID != "fake" {
		t.Fatalf("%+v opened=%d %v", cat, len(f.opened), err)
	}
}

// A server started with another secrets key says how to recover: enter the
// password again. It never opens the database without it.
func TestWrongKey_AsksForTheSecretAgain(t *testing.T) {
	dir, f := t.TempDir(), &fake{}
	c, err := open(t, dir, f).Create(acme(), "tarun")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := secretbox.New(bytes.Repeat([]byte{9}, secretbox.KeySize))
	s, err := Open(dir, other, f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Test(context.Background(), c.ID, "tarun"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "enter it again") {
		t.Fatalf("err = %v", err)
	}
	if len(f.opened) != 0 {
		t.Fatal("opened the database without the password")
	}
}
