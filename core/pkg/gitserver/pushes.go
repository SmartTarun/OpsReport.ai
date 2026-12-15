package gitserver

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// pushLog is kept inside the bare repository (git ignores unknown files).
const pushLog = "oprelease-pushes.jsonl"

// PushRecord is one ref update, from git push or the web editor.
type PushRecord struct {
	Push
	Via  string    `json:"via"` // git push | web editor
	Time time.Time `json:"time"`
}

// notify records a push and reports it through OnPush.
func (s *Server) notify(repoPath string, p Push, via string) {
	rec := PushRecord{Push: p, Via: via, Time: time.Now().UTC()}
	if b, err := json.Marshal(rec); err == nil {
		if f, err := os.OpenFile(filepath.Join(repoPath, pushLog), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}
	if s.OnPush != nil {
		s.OnPush(p)
	}
}

// Pushes returns up to n most recent pushes, newest first.
func (s *Server) Pushes(ctx context.Context, owner, name string, n int) ([]PushRecord, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	out := []PushRecord{}
	f, err := os.Open(filepath.Join(r.Path, pushLog))
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var p PushRecord
		if json.Unmarshal(sc.Bytes(), &p) == nil {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	if n > 0 && len(out) > n {
		out = out[:n]
	}
	return out, nil
}

// Tag is a tag and the commit it points to.
type Tag struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
}

// Tags lists tags (annotated tags resolved to their commit).
func (s *Server) Tags(ctx context.Context, owner, name string) ([]Tag, error) {
	r, err := s.Get(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	raw, err := s.run(ctx, r.Path, "for-each-ref", "--format=%(refname:short)%09%(*objectname)%09%(objectname)", "refs/tags")
	if err != nil {
		return nil, err
	}
	out := []Tag{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		c := f[1]
		if c == "" {
			c = f[2]
		}
		out = append(out, Tag{Name: f[0], Commit: c})
	}
	return out, nil
}
