package execrecord

import (
	"errors"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/internal/fixtures"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

const eu = "prod-eu-west-1"

var m = fixtures.Manifest()

// build appends events in order, chaining each to the previous record.
func build(t *testing.T, evs ...Record) []Record {
	t.Helper()
	var chain []Record
	for _, e := range evs {
		st, err := Replay(m, chain)
		if err != nil {
			t.Fatal(err)
		}
		var ok bool
		chain, ok, err = Append(m, chain, Next(st, e))
		if err != nil || !ok {
			t.Fatalf("append %s: %v", e.Event, err)
		}
	}
	return chain
}

func ev(e Event, serial int64, checksum string) Record {
	return Record{Workspace: eu, Event: e, LockID: "lock-7f3a", StateSerial: serial, StateChecksum: checksum, RecordedAt: "2026-12-09T14:05:00Z"}
}

var (
	acquire = ev(LockAcquired, 41, fixtures.D("tf-state-41"))
	success = ev(ApplySucceeded, 42, fixtures.D("tf-state-42"))
	failed  = ev(ApplyFailed, 42, fixtures.D("tf-state-42-partial"))
	rolled  = ev(RolledBack, 43, fixtures.D("tf-state-43"))
	release = ev(LockReleased, 42, fixtures.D("tf-state-42"))
)

func observeEU(string) Observed {
	return Observed{StateSerial: 42, StateChecksum: fixtures.D("tf-state-42-partial")}
}

func TestReplay_SuccessfulApplyReleasesCleanly(t *testing.T) {
	st, err := Replay(m, build(t, acquire, success, release))
	if err != nil || !st.Clean() || st.Length != 3 {
		t.Fatalf("err=%v clean=%v len=%d", err, st.Clean(), st.Length)
	}
}

func TestReplay_FailedApplyMustReleaseNext(t *testing.T) {
	if _, err := Replay(m, build(t, acquire, failed, release)); err != nil {
		t.Fatal(err)
	}
	chain := build(t, acquire, failed)
	st, _ := Replay(m, chain)
	_, _, err := Append(m, chain, Next(st, ev(ApplySucceeded, 43, fixtures.D("x"))))
	if !errors.Is(err, ErrLockNotReleased) {
		t.Fatalf("got %v", err)
	}
}

func TestReplay_RollbackMustReleaseNext(t *testing.T) {
	chain := build(t, acquire, success, rolled)
	st, _ := Replay(m, chain)
	if st.Clean() {
		t.Fatal("lock should still be held before release")
	}
	_, _, err := Append(m, chain, Next(st, ev(LockAcquired, 43, fixtures.D("tf-state-43"))))
	if !errors.Is(err, ErrLockNotReleased) {
		t.Fatalf("got %v", err)
	}
	if _, err := Replay(m, build(t, acquire, success, rolled, release)); err != nil {
		t.Fatal(err)
	}
}

// --- state-lock recovery ------------------------------------------------------

func TestRecover_AfterFailedApplyCrash(t *testing.T) {
	chain := build(t, acquire, failed) // process died before releasing
	recs, err := Recover(m, chain, observeEU, "2026-12-09T14:10:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Event != LockReleased || recs[0].LockID != "lock-7f3a" {
		t.Fatalf("unexpected recovery: %+v", recs)
	}
	chain = append(chain, recs...)
	st, err := Replay(m, chain)
	if err != nil || !st.Clean() {
		t.Fatalf("not clean after recovery: %v %v", err, st.HeldLocks())
	}
	again, err := Recover(m, chain, observeEU, "2026-12-09T14:11:00Z")
	if err != nil || len(again) != 0 {
		t.Fatalf("recovery must be idempotent, got %d records, err %v", len(again), err)
	}
}

func TestRecover_AfterRollbackCrash(t *testing.T) {
	chain := build(t, acquire, success, rolled)
	recs, err := Recover(m, chain, observeEU, "2026-12-09T14:10:00Z")
	if err != nil || len(recs) != 1 || recs[0].Event != LockReleased {
		t.Fatalf("%v %+v", err, recs)
	}
}

func TestRecover_MidApplyCrashIsMarkedFailedThenReleased(t *testing.T) {
	chain := build(t, acquire)
	recs, err := Recover(m, chain, observeEU, "2026-12-09T14:10:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Event != ApplyFailed || recs[1].Event != LockReleased {
		t.Fatalf("unexpected recovery: %+v", recs)
	}
	st, err := Replay(m, append(chain, recs...))
	if err != nil || !st.Clean() {
		t.Fatalf("%v %v", err, st.HeldLocks())
	}
}

func TestRecover_MultipleWorkspacesDeterministicOrder(t *testing.T) {
	us := Record{Workspace: "prod-us-east-1", Event: LockAcquired, LockID: "lock-us", StateSerial: 17, StateChecksum: fixtures.D("tf-state-us-17"), RecordedAt: "2026-12-09T14:05:00Z"}
	chain := build(t, us, acquire, failed)
	recs, err := Recover(m, chain, observeEU, "2026-12-09T14:10:00Z")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, r := range recs {
		got = append(got, r.Workspace+":"+string(r.Event))
	}
	want := []string{"prod-eu-west-1:lock_released", "prod-us-east-1:apply_failed", "prod-us-east-1:lock_released"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	a, _ := Recover(m, chain, observeEU, "2026-12-09T14:10:00Z")
	if d1, _ := a[2].Digest(); func() bool { d2, _ := recs[2].Digest(); return d1 != d2 }() {
		t.Fatal("recovery output must be deterministic")
	}
}

func TestRecover_OnCleanChainIsNoop(t *testing.T) {
	recs, err := Recover(m, build(t, acquire, success, release), observeEU, "t")
	if err != nil || len(recs) != 0 {
		t.Fatalf("%v %v", err, recs)
	}
	recs, err = Recover(m, nil, observeEU, "t")
	if err != nil || len(recs) != 0 {
		t.Fatalf("%v %v", err, recs)
	}
}

// --- lock rules ---------------------------------------------------------------

func TestLockRules(t *testing.T) {
	cases := []struct {
		name  string
		chain []Record
		next  Record
		want  error
	}{
		{"double acquire", []Record{acquire}, ev(LockAcquired, 41, fixtures.D("tf-state-41")), ErrLockHeld},
		{"release by other id", []Record{acquire}, func() Record { r := release; r.LockID = "lock-other"; return r }(), ErrLockNotHeld},
		{"apply without lock", nil, success, ErrLockNotHeld},
		{"release without lock", nil, release, ErrLockNotHeld},
		{"state drift at acquire", nil, ev(LockAcquired, 41, fixtures.D("someone-else-applied")), ErrStateDrift},
		{"serial drift at acquire", nil, ev(LockAcquired, 40, fixtures.D("tf-state-41")), ErrStateDrift},
		{"success without serial advance", []Record{acquire}, ev(ApplySucceeded, 41, fixtures.D("tf-state-41")), ErrSerialNotAdvanced},
		{"unbound workspace", nil, func() Record { r := acquire; r.Workspace = "staging"; return r }(), ErrUnknownWorkspace},
		{"unknown event", nil, func() Record { r := acquire; r.Event = "force_unlock"; return r }(), ErrInvalidRecord},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			chain := build(t, c.chain...)
			st, _ := Replay(m, chain)
			if _, _, err := Append(m, chain, Next(st, c.next)); !errors.Is(err, c.want) {
				t.Fatalf("got %v want %v", err, c.want)
			}
		})
	}
}

// --- idempotency & chain integrity -------------------------------------------

func TestAppend_IdempotentRetryAndForkDetection(t *testing.T) {
	chain := build(t, acquire, success)
	dup := chain[1]
	same, appended, err := Append(m, chain, dup)
	if err != nil || appended || len(same) != 2 {
		t.Fatalf("retry of an existing record must be a no-op: %v %v %d", err, appended, len(same))
	}
	fork := chain[1]
	fork.StateChecksum = fixtures.D("different")
	if _, _, err := Append(m, chain, fork); !errors.Is(err, ErrFork) {
		t.Fatalf("got %v", err)
	}
}

func TestReplay_ChainTamper(t *testing.T) {
	base := build(t, acquire, success, release)
	cases := map[string]func([]Record) []Record{
		"drop middle":    func(c []Record) []Record { return []Record{c[0], c[2]} },
		"reorder":        func(c []Record) []Record { return []Record{c[1], c[0], c[2]} },
		"edit history":   func(c []Record) []Record { c[1].StateChecksum = fixtures.D("forged"); return c },
		"other bundle":   func(c []Record) []Record { c[0].BundleDigest = fixtures.D("other"); return c },
		"truncate front": func(c []Record) []Record { return c[1:] },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := mutate(append([]Record(nil), base...))
			if _, err := Replay(m, c); err == nil {
				t.Fatal("tampered chain replayed")
			}
		})
	}
}

// --- signatures ---------------------------------------------------------------

func TestVerifySigned(t *testing.T) {
	executor := fixtures.Signer("executor")
	keys := dsse.NewKeyring(executor.Verifier())
	chain := build(t, acquire, failed, release)
	var envs []dsse.Envelope
	for _, r := range chain {
		e, err := Sign(r, executor)
		if err != nil {
			t.Fatal(err)
		}
		envs = append(envs, e)
	}
	recs, st, err := VerifySigned(m, envs, keys, 1)
	if err != nil || len(recs) != 3 || !st.Clean() {
		t.Fatalf("%v %d %v", err, len(recs), st.HeldLocks())
	}

	t.Run("untrusted executor", func(t *testing.T) {
		bad, _ := Sign(chain[2], fixtures.Signer("rogue"))
		forged := append(append([]dsse.Envelope(nil), envs[:2]...), bad)
		if _, _, err := VerifySigned(m, forged, keys, 1); !errors.Is(err, dsse.ErrThresholdNotMet) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("records against a modified bundle", func(t *testing.T) {
		other := fixtures.Manifest()
		other.Metadata.Author = "mallory"
		if _, _, err := VerifySigned(other, envs, keys, 1); err == nil {
			t.Fatal("records verified against a different bundle")
		}
	})
	t.Run("dropped release record leaves lock visible", func(t *testing.T) {
		_, st, err := VerifySigned(m, envs[:2], keys, 1)
		if err != nil || st.Clean() {
			t.Fatalf("truncated chain should replay with a held lock: %v %v", err, st.HeldLocks())
		}
	})
}
