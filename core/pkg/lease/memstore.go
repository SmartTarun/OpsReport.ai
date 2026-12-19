package lease

import (
	"context"
	"sort"
	"sync"
)

// MemStore is an in-process Store (tests, single-runner dev mode).
type MemStore struct {
	mu sync.Mutex
	m  map[string]Lease
}

// NewMemStore returns an empty MemStore.
func NewMemStore() *MemStore { return &MemStore{m: map[string]Lease{}} }

func (s *MemStore) Get(_ context.Context, key string) (Lease, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.m[key]
	return l, ok, nil
}

func (s *MemStore) CompareAndSwap(_ context.Context, key string, expect uint64, next Lease) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.m[key]
	if (!ok && expect != 0) || (ok && cur.Version != expect) {
		return false, nil
	}
	next.Takeover, next.Previous = false, nil
	s.m[key] = next
	return true, nil
}

// Lister is a Store that can list its records (for operators and the console).
type Lister interface {
	List(ctx context.Context) ([]Lease, error)
}

// List returns every record, sorted by key.
func (s *MemStore) List(context.Context) ([]Lease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Lease, 0, len(s.m))
	for _, l := range s.m {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
