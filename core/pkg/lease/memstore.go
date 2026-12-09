package lease

import (
	"context"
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
