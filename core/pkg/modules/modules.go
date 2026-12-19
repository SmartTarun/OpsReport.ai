// Package modules is the catalog of predefined Terraform modules: a
// platform-owned Git repository (usually hosted by Ops-release.ai) with one
// directory per module and a tag per release, named "<module>/v<version>"
// (e.g. "vpc/v1.2.0").
//
// Pipelines pin catalog modules by exact version. At release time the
// engine vendors each pinned module into the workspace (".modules/<name>"),
// so the module's code is covered by the config root hash, sealed in the
// bundle and identical in every environment; terraform init needs no network
// and no credentials.
package modules

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	ErrNotFound = errors.New("modules: not found")
	nameRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	versionRE   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
)

// ValidName reports whether s can name a catalog module.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// ValidVersion reports whether s is an exact semantic version (1.2.3).
func ValidVersion(s string) bool { return versionRE.MatchString(s) }

// Catalog reads modules from a bare (or normal) Git repository.
type Catalog struct {
	Repo   string // path of the repository
	GitBin string // default "git"
}

// Version is one release of a module.
type Version struct {
	Version string    `json:"version"`
	Tag     string    `json:"tag"`
	Commit  string    `json:"commit"`
	Date    time.Time `json:"date"`
}

// Input is a module variable.
type Input struct {
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
	Default     string `json:"default,omitempty"`
	Required    bool   `json:"required"`
}

// Module is a catalog entry, described at its latest version.
type Module struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Latest      string    `json:"latest"`
	Versions    []Version `json:"versions"` // newest first
	Inputs      []Input   `json:"inputs"`
	Outputs     []string  `json:"outputs"`
}

func (c Catalog) git(ctx context.Context, args ...string) ([]byte, error) {
	bin := c.GitBin
	if bin == "" {
		bin = "git"
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"--git-dir", c.gitDir()}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (c Catalog) gitDir() string {
	if st, err := os.Stat(filepath.Join(c.Repo, ".git")); err == nil && st.IsDir() {
		return filepath.Join(c.Repo, ".git")
	}
	return c.Repo
}

func semverLess(a, b string) bool {
	ma, mb := versionRE.FindStringSubmatch(a), versionRE.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			return x < y
		}
	}
	return false
}

// versions maps module name -> versions, newest first.
func (c Catalog) versions(ctx context.Context) (map[string][]Version, error) {
	if _, err := os.Stat(c.Repo); err != nil {
		return map[string][]Version{}, nil // no catalog yet
	}
	out, err := c.git(ctx, "for-each-ref", "--format=%(refname:strip=2)%09%(*objectname)%09%(objectname)%09%(creatordate:iso-strict)", "refs/tags/")
	if err != nil {
		return nil, err
	}
	m := map[string][]Version{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 4 {
			continue
		}
		name, ver, ok := strings.Cut(f[0], "/")
		if !ok || !ValidName(name) || !ValidVersion(ver) {
			continue
		}
		commit := f[1] // peeled annotated tag
		if commit == "" {
			commit = f[2]
		}
		d, _ := time.Parse(time.RFC3339, f[3])
		m[name] = append(m[name], Version{Version: strings.TrimPrefix(ver, "v"), Tag: f[0], Commit: commit, Date: d})
	}
	for _, vs := range m {
		sort.Slice(vs, func(i, j int) bool { return semverLess(vs[j].Version, vs[i].Version) })
	}
	return m, nil
}

// List returns every module that has at least one release.
func (c Catalog) List(ctx context.Context) ([]Module, error) {
	vs, err := c.versions(ctx)
	if err != nil {
		return nil, err
	}
	out := []Module{}
	for name, v := range vs {
		mod, err := c.describe(ctx, name, v)
		if err != nil {
			return nil, err
		}
		out = append(out, mod)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Get returns one module.
func (c Catalog) Get(ctx context.Context, name string) (Module, error) {
	vs, err := c.versions(ctx)
	if err != nil {
		return Module{}, err
	}
	v, ok := vs[name]
	if !ok {
		return Module{}, fmt.Errorf("%w: module %q", ErrNotFound, name)
	}
	return c.describe(ctx, name, v)
}

func (c Catalog) describe(ctx context.Context, name string, v []Version) (Module, error) {
	m := Module{Name: name, Latest: v[0].Version, Versions: v, Inputs: []Input{}, Outputs: []string{}}
	files, err := c.git(ctx, "ls-tree", "--name-only", v[0].Commit+":"+name)
	if err != nil {
		return m, nil // tag without the directory: listed, not described
	}
	for _, f := range strings.Fields(string(files)) {
		if !strings.HasSuffix(f, ".tf") && !strings.EqualFold(f, "README.md") {
			continue
		}
		raw, err := c.git(ctx, "cat-file", "blob", v[0].Commit+":"+name+"/"+f)
		if err != nil {
			continue
		}
		if strings.EqualFold(f, "README.md") {
			m.Description = readmeSummary(string(raw))
			continue
		}
		in, outs := parseHCL(string(raw))
		m.Inputs = append(m.Inputs, in...)
		m.Outputs = append(m.Outputs, outs...)
	}
	sort.Slice(m.Inputs, func(i, j int) bool {
		if m.Inputs[i].Required != m.Inputs[j].Required {
			return m.Inputs[i].Required
		}
		return m.Inputs[i].Name < m.Inputs[j].Name
	})
	sort.Strings(m.Outputs)
	return m, nil
}

func readmeSummary(s string) string {
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			return l
		}
	}
	return ""
}

var blockRE = regexp.MustCompile(`(?m)^\s*(variable|output)\s+"([A-Za-z0-9_-]+)"\s*\{`)

// parseHCL extracts variable and output declarations. It is a small scanner
// for the common layout, good enough to document a module; Terraform itself
// still validates the code.
func parseHCL(src string) ([]Input, []string) {
	var ins []Input
	var outs []string
	for _, m := range blockRE.FindAllStringSubmatchIndex(src, -1) {
		kind, name := src[m[2]:m[3]], src[m[4]:m[5]]
		body := blockBody(src, m[1]-1)
		if kind == "output" {
			outs = append(outs, name)
			continue
		}
		in := Input{Name: name, Required: true}
		for _, line := range topLevelAttrs(body) {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch k {
			case "type":
				in.Type = v
			case "description":
				in.Description = strings.Trim(v, `"`)
			case "default":
				in.Default, in.Required = v, false
			}
		}
		ins = append(ins, in)
	}
	return ins, outs
}

// blockBody returns the text between the brace at open and its match.
func blockBody(src string, open int) string {
	depth, inStr := 0, false
	for i := open; i < len(src); i++ {
		switch c := src[i]; {
		case c == '"' && (i == 0 || src[i-1] != '\\'):
			inStr = !inStr
		case inStr:
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return src[open+1 : i]
			}
		}
	}
	return src[open+1:]
}

// topLevelAttrs returns "k = v" lines at depth 0 of a block body, joining
// multi-line values.
func topLevelAttrs(body string) []string {
	var out []string
	var cur strings.Builder
	depth := 0
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") {
			continue
		}
		if depth == 0 && cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
		if depth == 0 && !strings.Contains(t, "=") {
			depth += strings.Count(t, "{") + strings.Count(t, "[") + strings.Count(t, "(") - strings.Count(t, "}") - strings.Count(t, "]") - strings.Count(t, ")")
			continue // nested block such as validation { ... }
		}
		if depth == 0 {
			cur.WriteString(t)
		} else if cur.Len() > 0 {
			cur.WriteString(" " + t)
		}
		depth += strings.Count(t, "{") + strings.Count(t, "[") + strings.Count(t, "(") - strings.Count(t, "}") - strings.Count(t, "]") - strings.Count(t, ")")
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// Resolve returns the release of name at an exact version.
func (c Catalog) Resolve(ctx context.Context, name, version string) (Version, error) {
	if !ValidName(name) || !ValidVersion(version) {
		return Version{}, fmt.Errorf("modules: %s@%s: name or version is invalid (versions are exact, e.g. 1.2.0)", name, version)
	}
	vs, err := c.versions(ctx)
	if err != nil {
		return Version{}, err
	}
	want := strings.TrimPrefix(version, "v")
	for _, v := range vs[name] {
		if v.Version == want {
			return v, nil
		}
	}
	return Version{}, fmt.Errorf("%w: module %s has no version %s", ErrNotFound, name, want)
}

// MaxModuleBytes caps a vendored module.
const MaxModuleBytes = 20 << 20

// Vendor writes module name at version into dest (replacing it) and returns
// the release it used.
func (c Catalog) Vendor(ctx context.Context, name, version, dest string) (Version, error) {
	v, err := c.Resolve(ctx, name, version)
	if err != nil {
		return v, err
	}
	raw, err := c.git(ctx, "archive", "--format=tar", v.Commit+":"+name)
	if err != nil {
		return v, fmt.Errorf("modules: %s@%s: %w", name, v.Version, err)
	}
	if err := os.RemoveAll(dest); err != nil {
		return v, err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return v, err
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return v, err
		}
		clean := filepath.Clean(filepath.FromSlash(h.Name))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return v, fmt.Errorf("modules: %s: unsafe path %q", name, h.Name)
		}
		p := filepath.Join(dest, clean)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return v, err
			}
		case tar.TypeReg:
			total += h.Size
			if total > MaxModuleBytes {
				return v, fmt.Errorf("modules: %s is larger than %d bytes", name, MaxModuleBytes)
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return v, err
			}
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return v, err
			}
			_, err = io.Copy(f, io.LimitReader(tr, h.Size))
			f.Close()
			if err != nil {
				return v, err
			}
		default:
			// symlinks and other types are skipped: modules are plain files
		}
	}
	return v, nil
}

// ParseHCL extracts the variables and outputs declared in Terraform source.
func ParseHCL(src string) ([]Input, []string) { return parseHCL(src) }
