package lease

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/SmartTarun/OpsReport.ai/core/internal/flock"
)

// FileStore is a Store backed by a directory on a POSIX filesystem, using flock
// for cross-process CAS. Suitable for a single host or a shared volume with
// working flock semantics. Production deployments plug in a networked Store
// (e.g. DynamoDB conditional writes, etcd, Postgres) behind the same interface.
type FileStore struct{ dir string }

// NewFileStore creates dir if needed.
func NewFileStore(dir string) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &FileStore{dir: dir}, nil
}

func (s *FileStore) path(key string) string {
	h := sha256.Sum256([]byte(key))
	return filepath.Join(s.dir, hex.EncodeToString(h[:16])+".lease.json")
}

func (s *FileStore) withLock(key string, fn func() error) error {
	f, err := os.OpenFile(s.path(key)+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := flock.Lock(f); err != nil {
		return err
	}
	defer flock.Unlock(f) //nolint:errcheck
	return fn()
}

func (s *FileStore) read(key string) (Lease, bool, error) {
	b, err := os.ReadFile(s.path(key))
	if errors.Is(err, os.ErrNotExist) {
		return Lease{}, false, nil
	}
	if err != nil {
		return Lease{}, false, err
	}
	var l Lease
	if err := json.Unmarshal(b, &l); err != nil {
		return Lease{}, false, fmt.Errorf("lease: corrupt record %s: %w", s.path(key), err)
	}
	return l, true, nil
}

func (s *FileStore) Get(_ context.Context, key string) (l Lease, ok bool, err error) {
	err = s.withLock(key, func() error { l, ok, err = s.read(key); return err })
	return
}

func (s *FileStore) CompareAndSwap(_ context.Context, key string, expect uint64, next Lease) (swapped bool, err error) {
	err = s.withLock(key, func() error {
		cur, ok, err := s.read(key)
		if err != nil {
			return err
		}
		if (!ok && expect != 0) || (ok && cur.Version != expect) {
			return nil
		}
		b, err := json.Marshal(next)
		if err != nil {
			return err
		}
		tmp := s.path(key) + ".tmp"
		if err := writeFileSync(tmp, b); err != nil {
			return err
		}
		if err := os.Rename(tmp, s.path(key)); err != nil { // atomic replace
			return err
		}
		swapped = true
		return nil
	})
	return
}

func writeFileSync(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// List returns every record, sorted by key.
func (s *FileStore) List(context.Context) ([]Lease, error) {
	names, err := filepath.Glob(filepath.Join(s.dir, "*.lease.json"))
	if err != nil {
		return nil, err
	}
	out := make([]Lease, 0, len(names))
	for _, n := range names {
		b, err := os.ReadFile(n)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var l Lease
		if err := json.Unmarshal(b, &l); err != nil {
			return nil, fmt.Errorf("lease: corrupt record %s: %w", n, err)
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}
