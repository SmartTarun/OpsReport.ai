// Package journal is an append-only, hash-chained event log for apply and
// recovery actions. Each entry commits to the previous entry's hash, so any
// edit, deletion or reordering is detected by Verify. Signing the chain head
// into the Release Bundle is done by the attestation module; this package only
// guarantees tamper evidence and gives the apply wrapper its idempotency index.
package journal

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/internal/flock"
)

// Kind enumerates journal event types.
type Kind string

const (
	KindApplyStarted     Kind = "apply.started"
	KindApplySucceeded   Kind = "apply.succeeded"
	KindApplyFailed      Kind = "apply.failed"
	KindApplyInterrupted Kind = "apply.interrupted"
	KindApplySkipped     Kind = "apply.skipped"
	KindRollbackStarted  Kind = "rollback.started"
	KindRollbackDone     Kind = "rollback.succeeded"
	KindRollbackFailed   Kind = "rollback.failed"
	KindLockForceUnlock  Kind = "recovery.force_unlock"
	KindLeaseTakeover    Kind = "recovery.lease_takeover"
	KindLeaseReleased    Kind = "lease.released"
)

// GenesisHash is the PrevHash of the first entry.
const GenesisHash = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

// Entry is one journal record.
type Entry struct {
	Seq            uint64            `json:"seq"`
	Time           time.Time         `json:"time"`
	Kind           Kind              `json:"kind"`
	IdempotencyKey string            `json:"idempotencyKey,omitempty"`
	Workspace      string            `json:"workspace,omitempty"`
	PlanDigest     string            `json:"planDigest,omitempty"`
	Holder         string            `json:"holder,omitempty"`
	LeaseToken     uint64            `json:"leaseToken,omitempty"`
	Detail         map[string]string `json:"detail,omitempty"`
	PrevHash       string            `json:"prevHash"`
	Hash           string            `json:"hash"`
}

func (e Entry) computeHash() (string, error) {
	e.Hash = ""
	b, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Journal appends to a JSONL file. Safe for concurrent use across processes.
type Journal struct {
	path string
	now  func() time.Time
}

// Open verifies the existing chain and returns a Journal.
func Open(path string) (*Journal, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	if err := Verify(path); err != nil {
		return nil, err
	}
	return &Journal{path: path, now: func() time.Time { return time.Now().UTC() }}, nil
}

// Path returns the file path.
func (j *Journal) Path() string { return j.path }

// Append adds e, filling Seq, Time, PrevHash and Hash. Entries are fsynced.
func (j *Journal) Append(e Entry) (Entry, error) {
	f, err := os.OpenFile(j.path, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return Entry{}, err
	}
	defer f.Close()
	if err := flock.Lock(f); err != nil {
		return Entry{}, err
	}
	defer flock.Unlock(f) //nolint:errcheck

	last, err := lastEntry(j.path)
	if err != nil {
		return Entry{}, err
	}
	e.Seq, e.PrevHash = 1, GenesisHash
	if last != nil {
		e.Seq, e.PrevHash = last.Seq+1, last.Hash
	}
	if e.Time.IsZero() {
		e.Time = j.now()
	}
	if e.Hash, err = e.computeHash(); err != nil {
		return Entry{}, err
	}
	b, err := json.Marshal(e)
	if err != nil {
		return Entry{}, err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		return Entry{}, err
	}
	return e, f.Sync()
}

// Last returns the most recent entry for key with the given kind.
func (j *Journal) Last(key string, kind Kind) (Entry, bool, error) {
	all, err := ReadAll(j.path)
	if err != nil {
		return Entry{}, false, err
	}
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].IdempotencyKey == key && all[i].Kind == kind {
			return all[i], true, nil
		}
	}
	return Entry{}, false, nil
}

// ReadAll parses every entry.
func ReadAll(path string) ([]Entry, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Entry
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for line := 1; sc.Scan(); line++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("journal: line %d: %w", line, err)
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

func lastEntry(path string) (*Entry, error) {
	all, err := ReadAll(path)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return &all[len(all)-1], nil
}

// ErrBroken is returned when the chain fails verification.
var ErrBroken = errors.New("journal: hash chain broken")

// Verify checks sequence numbers, hashes and links. Returns the head hash via
// Head for signing.
func Verify(path string) error {
	_, err := Head(path)
	return err
}

// Head verifies the chain and returns the hash of the last entry (or GenesisHash).
func Head(path string) (string, error) {
	all, err := ReadAll(path)
	if err != nil {
		return "", err
	}
	prev := GenesisHash
	for i, e := range all {
		h, err := e.computeHash()
		if err != nil {
			return "", err
		}
		if e.Seq != uint64(i+1) || e.PrevHash != prev || e.Hash != h {
			return "", fmt.Errorf("%w at seq %d", ErrBroken, i+1)
		}
		prev = e.Hash
	}
	return prev, nil
}
