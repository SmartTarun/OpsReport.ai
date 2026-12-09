package journal_test

import (
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
)

func TestAppendAndChain(t *testing.T) {
	p := t.TempDir() + "/j.jsonl"
	j, err := journal.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	e1, err := j.Append(journal.Entry{Kind: journal.KindApplyStarted, IdempotencyKey: "ws/abc", LeaseToken: 1})
	if err != nil {
		t.Fatal(err)
	}
	e2, _ := j.Append(journal.Entry{Kind: journal.KindApplySucceeded, IdempotencyKey: "ws/abc", LeaseToken: 1})
	if e1.Seq != 1 || e2.Seq != 2 || e2.PrevHash != e1.Hash || e1.PrevHash != journal.GenesisHash {
		t.Fatalf("bad chain: %+v %+v", e1, e2)
	}
	if err := journal.Verify(p); err != nil {
		t.Fatal(err)
	}
}

func TestLastByKey(t *testing.T) {
	p := t.TempDir() + "/j.jsonl"
	j, _ := journal.Open(p)
	j.Append(journal.Entry{Kind: journal.KindApplyStarted, IdempotencyKey: "a"})
	j.Append(journal.Entry{Kind: journal.KindApplyFailed, IdempotencyKey: "a"})
	j.Append(journal.Entry{Kind: journal.KindApplySucceeded, IdempotencyKey: "b"})
	got, ok, err := j.Last("a", journal.KindApplySucceeded)
	if err != nil || ok {
		t.Fatalf("a never succeeded: %+v %v %v", got, ok, err)
	}
	got, ok, _ = j.Last("b", journal.KindApplySucceeded)
	if !ok || got.IdempotencyKey != "b" {
		t.Fatal("b succeeded")
	}
}

func TestTamperDetected(t *testing.T) {
	p := t.TempDir() + "/j.jsonl"
	j, _ := journal.Open(p)
	j.Append(journal.Entry{Kind: journal.KindApplyStarted, IdempotencyKey: "a"})
	j.Append(journal.Entry{Kind: journal.KindApplyFailed, IdempotencyKey: "a"})
	b, _ := os.ReadFile(p)
	os.WriteFile(p, []byte(strings.Replace(string(b), "apply.failed", "apply.succeeded", 1)), 0o600)
	if err := journal.Verify(p); err == nil {
		t.Fatal("tampering not detected")
	}
	if _, err := journal.Open(p); err == nil {
		t.Fatal("Open must refuse a broken chain")
	}
}

func TestReopenContinuesChainAcrossWriters(t *testing.T) {
	p := t.TempDir() + "/j.jsonl"
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j, err := journal.Open(p)
			if err != nil {
				t.Error(err)
				return
			}
			for k := 0; k < 10; k++ {
				if _, err := j.Append(journal.Entry{Kind: journal.KindApplyStarted, IdempotencyKey: "x"}); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if err := journal.Verify(p); err != nil {
		t.Fatal(err)
	}
	all, _ := journal.ReadAll(p)
	if len(all) != 80 || all[79].Seq != 80 {
		t.Fatalf("got %d entries", len(all))
	}
}
