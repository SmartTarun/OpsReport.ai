// Package execrecord holds apply-time facts about a release bundle (Terraform
// lock ids, observed state checksums, outcomes) as a signed, hash-chained log.
// Records point at the bundle digest; they never modify the bundle.
//
// Invariants enforced by Replay:
//   - records form an unbroken hash chain (sequence + previous digest);
//   - a workspace lock is acquired only when free and released only by its holder;
//   - the first lock acquisition for a workspace must observe exactly the state
//     the bundle was planned against (no drift);
//   - after apply_failed or rolled_back, the next record for that workspace
//     must release the lock.
//
// Recover computes the records that bring any interrupted chain back to a
// fully released state. It is idempotent: on a clean chain it returns nothing.
package execrecord

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/intoto"
)

const (
	SchemaVersion = "oprelease.ai/execution-record/v1"
	PredicateType = "https://oprelease.ai/attestation/execution-record/v1"
)

type Event string

const (
	LockAcquired   Event = "lock_acquired"
	ApplySucceeded Event = "apply_succeeded"
	ApplyFailed    Event = "apply_failed"
	RolledBack     Event = "rolled_back"
	LockReleased   Event = "lock_released"
)

var (
	ErrInvalidRecord     = errors.New("execrecord: invalid record")
	ErrChainBroken       = errors.New("execrecord: hash chain broken")
	ErrWrongBundle       = errors.New("execrecord: record is for a different bundle")
	ErrLockHeld          = errors.New("execrecord: lock already held")
	ErrLockNotHeld       = errors.New("execrecord: lock not held by this id")
	ErrLockNotReleased   = errors.New("execrecord: lock must be released after a failed or rolled-back apply")
	ErrStateDrift        = errors.New("execrecord: state at lock time differs from the bundle's state binding")
	ErrUnknownWorkspace  = errors.New("execrecord: workspace not bound in bundle")
	ErrFork              = errors.New("execrecord: a different record already exists at this sequence")
	ErrSerialNotAdvanced = errors.New("execrecord: successful apply must advance the state serial")
)

type Record struct {
	SchemaVersion    string `json:"schemaVersion"`
	BundleDigest     string `json:"bundleDigest"`
	Sequence         int64  `json:"sequence"`
	PrevRecordDigest string `json:"prevRecordDigest"` // "" for sequence 0
	Workspace        string `json:"workspace"`
	Event            Event  `json:"event"`
	LockID           string `json:"lockId"`
	StateSerial      int64  `json:"stateSerial"`
	StateChecksum    string `json:"stateChecksum"`
	RecordedAt       string `json:"recordedAt"`
	Reason           string `json:"reason"`
}

// Digest is sha256 over the canonical record.
func (r Record) Digest() (string, error) {
	b, err := canonical.Marshal(r)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func (r Record) validate() error {
	if r.SchemaVersion != SchemaVersion || r.Workspace == "" || r.LockID == "" || r.RecordedAt == "" || r.StateChecksum == "" {
		return fmt.Errorf("%w: seq %d: schemaVersion, workspace, lockId, stateChecksum and recordedAt required", ErrInvalidRecord, r.Sequence)
	}
	switch r.Event {
	case LockAcquired, ApplySucceeded, ApplyFailed, RolledBack, LockReleased:
	default:
		return fmt.Errorf("%w: seq %d: unknown event %q", ErrInvalidRecord, r.Sequence, r.Event)
	}
	return nil
}

// Sign wraps the record as an in-toto statement about its bundle.
func Sign(r Record, signers ...dsse.Signer) (dsse.Envelope, error) {
	if err := r.validate(); err != nil {
		return dsse.Envelope{}, err
	}
	return intoto.SignStatement(bundle.SubjectFor(r.BundleDigest), PredicateType, r, signers...)
}

type workspaceState struct {
	lockID       string
	lockSerial   int64
	mustRelease  bool
	everAcquired bool
	lastEvent    Event
	lastSerial   int64
	lastChecksum string
}

// State summarises a replayed chain.
type State struct {
	BundleDigest string
	Length       int64
	HeadDigest   string
	ws           map[string]*workspaceState
}

// HeldLocks returns workspace -> lock id for every lock still held.
func (s State) HeldLocks() map[string]string {
	out := map[string]string{}
	for w, st := range s.ws {
		if st.lockID != "" {
			out[w] = st.lockID
		}
	}
	return out
}

// Clean reports whether no lock is held.
func (s State) Clean() bool { return len(s.HeldLocks()) == 0 }

// Replay validates records against the bundle and returns the resulting state.
func Replay(m bundle.Manifest, records []Record) (State, error) {
	digest, err := m.Digest()
	if err != nil {
		return State{}, err
	}
	bindings := map[string]bundle.StateBinding{}
	for _, b := range m.StateBindings {
		bindings[b.Workspace] = b
	}
	st := State{BundleDigest: digest, ws: map[string]*workspaceState{}}
	for i, r := range records {
		if err := r.validate(); err != nil {
			return State{}, err
		}
		if r.BundleDigest != digest {
			return State{}, fmt.Errorf("%w: seq %d", ErrWrongBundle, r.Sequence)
		}
		if r.Sequence != int64(i) || r.PrevRecordDigest != st.HeadDigest {
			return State{}, fmt.Errorf("%w: at index %d", ErrChainBroken, i)
		}
		bind, ok := bindings[r.Workspace]
		if !ok {
			return State{}, fmt.Errorf("%w: %q", ErrUnknownWorkspace, r.Workspace)
		}
		w := st.ws[r.Workspace]
		if w == nil {
			w = &workspaceState{}
			st.ws[r.Workspace] = w
		}
		if w.mustRelease && r.Event != LockReleased {
			return State{}, fmt.Errorf("%w: workspace %q seq %d is %s", ErrLockNotReleased, r.Workspace, r.Sequence, r.Event)
		}
		switch r.Event {
		case LockAcquired:
			if w.lockID != "" {
				return State{}, fmt.Errorf("%w: %q by %q", ErrLockHeld, r.Workspace, w.lockID)
			}
			if !w.everAcquired && (r.StateChecksum != bind.StateChecksum || r.StateSerial != bind.StateSerial) {
				return State{}, fmt.Errorf("%w: %q observed serial %d %s, bundle pinned %d %s",
					ErrStateDrift, r.Workspace, r.StateSerial, r.StateChecksum, bind.StateSerial, bind.StateChecksum)
			}
			w.lockID, w.lockSerial, w.everAcquired = r.LockID, r.StateSerial, true
		case ApplySucceeded, ApplyFailed, RolledBack:
			if w.lockID == "" || w.lockID != r.LockID {
				return State{}, fmt.Errorf("%w: %q %s by %q", ErrLockNotHeld, r.Workspace, r.Event, r.LockID)
			}
			if r.Event == ApplySucceeded && r.StateSerial <= w.lockSerial {
				return State{}, fmt.Errorf("%w: %q %d -> %d", ErrSerialNotAdvanced, r.Workspace, w.lockSerial, r.StateSerial)
			}
			w.mustRelease = r.Event != ApplySucceeded
		case LockReleased:
			if w.lockID == "" || w.lockID != r.LockID {
				return State{}, fmt.Errorf("%w: %q release by %q", ErrLockNotHeld, r.Workspace, r.LockID)
			}
			w.lockID, w.mustRelease = "", false
		}
		w.lastEvent, w.lastSerial, w.lastChecksum = r.Event, r.StateSerial, r.StateChecksum
		if st.HeadDigest, err = r.Digest(); err != nil {
			return State{}, err
		}
		st.Length++
	}
	return st, nil
}

// Next fills in the chain fields (bundle digest, sequence, previous digest)
// for a record to be appended after state.
func Next(st State, r Record) Record {
	r.SchemaVersion = SchemaVersion
	r.BundleDigest = st.BundleDigest
	r.Sequence = st.Length
	r.PrevRecordDigest = st.HeadDigest
	return r
}

// Append adds r to the chain. Appending a record identical to the one
// already at its sequence is a no-op (returns appended=false), which makes
// retried writes safe. A different record at an existing sequence is a fork.
func Append(m bundle.Manifest, records []Record, r Record) ([]Record, bool, error) {
	if r.Sequence < int64(len(records)) {
		have, _ := records[r.Sequence].Digest()
		want, err := r.Digest()
		if err != nil {
			return nil, false, err
		}
		if have == want {
			return records, false, nil
		}
		return nil, false, fmt.Errorf("%w: seq %d", ErrFork, r.Sequence)
	}
	next := append(append([]Record(nil), records...), r)
	if _, err := Replay(m, next); err != nil {
		return nil, false, err
	}
	return next, true, nil
}

// Observed is the workspace state seen by the recovering process.
type Observed struct {
	StateSerial   int64
	StateChecksum string
}

// Recover returns the records that release every held lock. A workspace
// interrupted mid-apply (lock held, no outcome) is first marked apply_failed,
// since an unconfirmed apply must not be treated as a success. On a clean
// chain Recover returns no records, so it is safe to run repeatedly.
func Recover(m bundle.Manifest, records []Record, observe func(workspace string) Observed, recordedAt string) ([]Record, error) {
	st, err := Replay(m, records)
	if err != nil {
		return nil, err
	}
	var workspaces []string
	for w, ws := range st.ws {
		if ws.lockID != "" {
			workspaces = append(workspaces, w)
		}
	}
	sort.Strings(workspaces)
	var out []Record
	chain := append([]Record(nil), records...)
	for _, w := range workspaces {
		ws := st.ws[w]
		obs := observe(w)
		var steps []Event
		if !ws.mustRelease && ws.lastEvent == LockAcquired {
			steps = append(steps, ApplyFailed)
		}
		steps = append(steps, LockReleased)
		for _, ev := range steps {
			cur, err := Replay(m, chain)
			if err != nil {
				return nil, err
			}
			r := Next(cur, Record{
				Workspace: w, Event: ev, LockID: ws.lockID,
				StateSerial: obs.StateSerial, StateChecksum: obs.StateChecksum,
				RecordedAt: recordedAt, Reason: "recovery: automatic lock release",
			})
			if chain, _, err = Append(m, chain, r); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// VerifySigned authenticates a chain of signed records and replays it.
func VerifySigned(m bundle.Manifest, envs []dsse.Envelope, keys dsse.Keyring, threshold int) ([]Record, State, error) {
	digest, err := m.Digest()
	if err != nil {
		return nil, State{}, err
	}
	subject := bundle.SubjectFor(digest)
	records := make([]Record, 0, len(envs))
	for i, env := range envs {
		var r Record
		if _, err := intoto.VerifyStatement(env, keys, threshold, subject, PredicateType, &r); err != nil {
			return nil, State{}, fmt.Errorf("execrecord: envelope %d: %w", i, err)
		}
		records = append(records, r)
	}
	st, err := Replay(m, records)
	return records, st, err
}
