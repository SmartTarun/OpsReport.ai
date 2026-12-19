package cloudagent

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite: single static binary, air-gap friendly
)

// Memory kinds.
const (
	KindScan   = "scan"   // a full report
	KindAccept = "accept" // a person accepted a finding's risk
	KindRevoke = "revoke" // a person withdrew an acceptance
	KindNote   = "note"   // something the agent should remember
	KindAdvice = "advice" // a hosting recommendation
	KindEmail  = "email"  // a drafted email
)

// Entry is one memory. Entries are append-only and hash-chained: nothing is
// updated or deleted, and Verify detects any edit made outside the agent.
type Entry struct {
	Seq      int64           `json:"seq"`
	Scope    string          `json:"scope"` // engagement id: memories never cross scopes
	Kind     string          `json:"kind"`
	Key      string          `json:"key"` // idempotency key within scope and kind
	At       time.Time       `json:"at"`
	Actor    string          `json:"actor"`
	Body     json.RawMessage `json:"body"`
	PrevHash string          `json:"prevHash"`
	Hash     string          `json:"hash"`
}

// Memory is the agent's memory in SQLite.
type Memory struct {
	db  *sql.DB
	mu  sync.Mutex
	now func() time.Time
}

const memoryDDL = `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
CREATE TABLE IF NOT EXISTS agent_memory (
  seq INTEGER PRIMARY KEY, scope TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL,
  at TEXT NOT NULL, actor TEXT NOT NULL, body TEXT NOT NULL,
  prev_hash TEXT NOT NULL, hash TEXT NOT NULL,
  UNIQUE(scope, kind, key));
CREATE INDEX IF NOT EXISTS agent_memory_scope ON agent_memory(scope, kind, seq);
CREATE TRIGGER IF NOT EXISTS agent_memory_no_update BEFORE UPDATE ON agent_memory
  BEGIN SELECT RAISE(ABORT, 'agent memory is append-only'); END;
CREATE TRIGGER IF NOT EXISTS agent_memory_no_delete BEFORE DELETE ON agent_memory
  BEGIN SELECT RAISE(ABORT, 'agent memory is append-only'); END;`

// GenesisHash is the PrevHash of the first entry.
const GenesisHash = "sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"

// OpenMemory opens (or creates) the memory database at path.
func OpenMemory(path string) (*Memory, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(memoryDDL); err != nil {
		db.Close()
		return nil, fmt.Errorf("cloudagent: memory: %w", err)
	}
	return &Memory{db: db, now: time.Now}, nil
}

// Close closes the database.
func (m *Memory) Close() error { return m.db.Close() }

func (e Entry) computeHash() string {
	h := sha256.New()
	for _, s := range []string{fmt.Sprint(e.Seq), e.Scope, e.Kind, e.Key, e.At.UTC().Format(time.RFC3339Nano), e.Actor, string(e.Body), e.PrevHash} {
		fmt.Fprintf(h, "%d:%s|", len(s), s)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// ErrScope is a missing or invalid scope.
var ErrScope = errors.New("cloudagent: memory needs a scope (engagement id)")

// Remember stores an entry. With the same scope, kind and key it is a no-op
// that returns the stored entry (created = false), so retries are safe.
func (m *Memory) Remember(ctx context.Context, scope, kind, key, actor string, body any) (Entry, bool, error) {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return Entry{}, false, ErrScope
	}
	raw, err := canonicalJSON(body)
	if err != nil {
		return Entry{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, false, err
	}
	defer tx.Rollback()
	if key != "" {
		if e, err := scanEntry(tx.QueryRowContext(ctx, `SELECT seq,scope,kind,key,at,actor,body,prev_hash,hash FROM agent_memory WHERE scope=? AND kind=? AND key=?`, scope, kind, key)); err == nil {
			return e, false, nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return Entry{}, false, err
		}
	}
	prev, seq := GenesisHash, int64(1)
	var last sql.NullString
	var lastSeq sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT seq, hash FROM agent_memory ORDER BY seq DESC LIMIT 1`).Scan(&lastSeq, &last); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Entry{}, false, err
	}
	if last.Valid {
		prev, seq = last.String, lastSeq.Int64+1
	}
	e := Entry{Seq: seq, Scope: scope, Kind: kind, Key: key, At: m.now().UTC(), Actor: actor, Body: raw, PrevHash: prev}
	if e.Key == "" {
		e.Key = fmt.Sprint(seq)
	}
	e.Hash = e.computeHash()
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_memory(seq,scope,kind,key,at,actor,body,prev_hash,hash) VALUES(?,?,?,?,?,?,?,?,?)`,
		e.Seq, e.Scope, e.Kind, e.Key, e.At.Format(time.RFC3339Nano), e.Actor, string(e.Body), e.PrevHash, e.Hash); err != nil {
		return Entry{}, false, err
	}
	return e, true, tx.Commit()
}

type rowScanner interface{ Scan(...any) error }

func scanEntry(r rowScanner) (Entry, error) {
	var e Entry
	var at, body string
	if err := r.Scan(&e.Seq, &e.Scope, &e.Kind, &e.Key, &at, &e.Actor, &body, &e.PrevHash, &e.Hash); err != nil {
		return e, err
	}
	e.At, _ = time.Parse(time.RFC3339Nano, at)
	e.Body = json.RawMessage(body)
	return e, nil
}

// List returns a scope's entries of one kind ("" = all kinds), newest first.
func (m *Memory) List(ctx context.Context, scope, kind string, limit int) ([]Entry, error) {
	if scope == "" {
		return nil, ErrScope
	}
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	q := `SELECT seq,scope,kind,key,at,actor,body,prev_hash,hash FROM agent_memory WHERE scope=?`
	args := []any{scope}
	if kind != "" {
		q += ` AND kind=?`
		args = append(args, kind)
	}
	q += ` ORDER BY seq DESC LIMIT ?`
	args = append(args, limit)
	rows, err := m.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Verify walks the whole chain and reports the first broken link.
func (m *Memory) Verify(ctx context.Context) (int, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT seq,scope,kind,key,at,actor,body,prev_hash,hash FROM agent_memory ORDER BY seq`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	prev, n := GenesisHash, 0
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return n, err
		}
		if e.PrevHash != prev || e.computeHash() != e.Hash {
			return n, fmt.Errorf("cloudagent: memory entry %d was changed outside the agent", e.Seq)
		}
		prev, n = e.Hash, n+1
	}
	return n, rows.Err()
}

// SaveScan records a report; the same report twice is stored once.
func (m *Memory) SaveScan(ctx context.Context, r Report, actor string) error {
	d, err := r.Digest()
	if err != nil {
		return err
	}
	_, _, err = m.Remember(ctx, r.Scope, KindScan, r.Environment.Name+"|"+d, actor, r)
	return err
}

// LastScan returns the newest report for an environment (nil if none).
func (m *Memory) LastScan(ctx context.Context, scope, env string) (*Report, Entry, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT seq,scope,kind,key,at,actor,body,prev_hash,hash FROM agent_memory WHERE scope=? AND kind=? AND substr(key,1,?)=? ORDER BY seq DESC LIMIT 1`, scope, KindScan, len(env)+1, env+"|")
	if err != nil {
		return nil, Entry{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, Entry{}, rows.Err()
	}
	e, err := scanEntry(rows)
	if err != nil {
		return nil, Entry{}, err
	}
	var r Report
	if err := json.Unmarshal(e.Body, &r); err != nil {
		return nil, e, err
	}
	return &r, e, nil
}

// Acceptance is a person's decision to live with a finding.
type Acceptance struct {
	FindingID string `json:"findingId"`
	Reason    string `json:"reason"`
	By        string `json:"by"`
}

// Accept records that a person accepted a finding's risk. Accepted findings
// stay in reports (marked) but no longer fail the gate or lower the score.
func (m *Memory) Accept(ctx context.Context, scope, findingID, by, reason string) (Entry, error) {
	if strings.TrimSpace(reason) == "" {
		return Entry{}, fmt.Errorf("%w: accepting a risk needs a reason", ErrInput)
	}
	n, err := m.count(ctx, scope, findingID)
	if err != nil {
		return Entry{}, err
	}
	e, _, err := m.Remember(ctx, scope, KindAccept, fmt.Sprintf("%s#%d", findingID, n), by, Acceptance{FindingID: findingID, Reason: reason, By: by})
	return e, err
}

// Revoke withdraws an acceptance.
func (m *Memory) Revoke(ctx context.Context, scope, findingID, by string) (Entry, error) {
	n, err := m.count(ctx, scope, findingID)
	if err != nil {
		return Entry{}, err
	}
	e, _, err := m.Remember(ctx, scope, KindRevoke, fmt.Sprintf("%s#%d", findingID, n), by, Acceptance{FindingID: findingID, By: by})
	return e, err
}

// count is how many accept/revoke decisions a finding has had, so each new
// decision gets its own key.
func (m *Memory) count(ctx context.Context, scope, id string) (int, error) {
	var n int
	err := m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_memory WHERE scope=? AND kind IN (?,?) AND json_extract(body,'$.findingId')=?`, scope, KindAccept, KindRevoke, id).Scan(&n)
	return n, err
}

// Accepted returns finding id -> who accepted it, for current acceptances.
func (m *Memory) Accepted(ctx context.Context, scope string) (map[string]string, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT kind, body FROM agent_memory WHERE scope=? AND kind IN (?,?) ORDER BY seq`, scope, KindAccept, KindRevoke)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var kind, body string
		if err := rows.Scan(&kind, &body); err != nil {
			return nil, err
		}
		var a Acceptance
		if json.Unmarshal([]byte(body), &a) != nil {
			continue
		}
		if kind == KindAccept {
			out[a.FindingID] = a.By
		} else {
			delete(out, a.FindingID)
		}
	}
	return out, rows.Err()
}

// Note is a free-text memory.
type Note struct {
	Text string   `json:"text"`
	Tags []string `json:"tags,omitempty"`
}

// Recall returns the scope's notes as text, newest first, for model prompts.
func (m *Memory) Recall(ctx context.Context, scope string, limit int) ([]string, error) {
	es, err := m.List(ctx, scope, KindNote, limit)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range es {
		var n Note
		if json.Unmarshal(e.Body, &n) == nil && n.Text != "" {
			out = append(out, n.Text)
		}
	}
	return out, nil
}
