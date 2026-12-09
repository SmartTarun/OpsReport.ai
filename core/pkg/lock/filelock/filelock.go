//go:build unix

// Package filelock is a cross-process Locker backed by a shared directory.
// Lease records are JSON files; a per-resource flock(2) guard serialises the
// read-check-write so concurrent processes cannot both win. The kernel drops
// the guard if a process dies, and lease expiry recovers the lock itself.
package filelock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/memlock"
)

type Option func(*Locker)

func WithClock(now func() time.Time) Option { return func(l *Locker) { l.now = now } }

type Locker struct {
	dir string
	now func() time.Time
}

var _ lock.Locker = (*Locker)(nil)

func New(dir string, opts ...Option) (*Locker, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l := &Locker{dir: dir, now: time.Now}
	for _, o := range opts {
		o(l)
	}
	return l, nil
}

func (l *Locker) path(res string) string {
	sum := sha256.Sum256([]byte(res))
	return filepath.Join(l.dir, hex.EncodeToString(sum[:8]))
}

// guarded runs fn while holding an exclusive flock on the resource's guard file.
func (l *Locker) guarded(res string, fn func(lease string) error) error {
	p := l.path(res)
	g, err := os.OpenFile(p+".guard", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer g.Close()
	if err := syscall.Flock(int(g.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("flock: %w", err)
	}
	defer syscall.Flock(int(g.Fd()), syscall.LOCK_UN)
	return fn(p + ".lease")
}

func read(p string) (lock.Info, bool, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return lock.Info{}, false, nil
	}
	if err != nil {
		return lock.Info{}, false, err
	}
	var in lock.Info
	if err := json.Unmarshal(b, &in); err != nil {
		// A torn write from a crashed holder is treated as no lease.
		return lock.Info{}, false, nil
	}
	return in, true, nil
}

// write is atomic: temp file + fsync + rename.
func write(p string, in lock.Info) error {
	b, _ := json.Marshal(in)
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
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
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (l *Locker) Acquire(_ context.Context, res, holder string, ttl time.Duration) (out lock.Info, err error) {
	err = l.guarded(res, func(p string) error {
		cur, ok, err := read(p)
		if err != nil {
			return err
		}
		now := l.now()
		if ok && now.Before(cur.Expires) {
			return lock.ErrHeld
		}
		out = lock.Info{ID: memlock.NewID(), Resource: res, Holder: holder, Acquired: now, Expires: now.Add(ttl)}
		return write(p, out)
	})
	return out, err
}

func (l *Locker) Renew(_ context.Context, info lock.Info, ttl time.Duration) (out lock.Info, err error) {
	err = l.guarded(info.Resource, func(p string) error {
		cur, ok, err := read(p)
		if err != nil {
			return err
		}
		now := l.now()
		if !ok || cur.ID != info.ID || !now.Before(cur.Expires) {
			return lock.ErrNotHeld
		}
		cur.Expires = now.Add(ttl)
		out = cur
		return write(p, cur)
	})
	return out, err
}

func (l *Locker) Release(_ context.Context, info lock.Info) error {
	return l.guarded(info.Resource, func(p string) error {
		cur, ok, err := read(p)
		if err != nil || !ok || cur.ID != info.ID {
			return err
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}
