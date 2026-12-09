// Command boundarycheck enforces the Open-Core / Enterprise split:
//
//  1. Nothing under core/ may import the enterprise module.
//  2. enterprise/ may import core only through core/pkg/... (the public API).
//  3. core/go.mod may not require the enterprise module.
//
// It runs as the required "boundary" CI check. Usage: boundarycheck [repo-root]
package main

import (
	"bufio"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	root       = "github.com/SmartTarun/OpsReport.ai/"
	coreMod    = root + "core"
	coreAPI    = root + "core/pkg/"
	enterprise = root + "enterprise"
)

func Check(repo string) ([]string, error) {
	var v []string
	for _, area := range []string{"core", "enterprise"} {
		dir := filepath.Join(repo, area)
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				rel, _ := filepath.Rel(repo, p)
				switch {
				case area == "core" && (path == enterprise || strings.HasPrefix(path, enterprise+"/")):
					v = append(v, fmt.Sprintf("%s: core must not import enterprise (%s)", rel, path))
				case area == "enterprise" && (path == coreMod || strings.HasPrefix(path, coreMod+"/")) &&
					!strings.HasPrefix(path, coreAPI):
					v = append(v, fmt.Sprintf("%s: enterprise may only import core/pkg/... (%s)", rel, path))
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	gm, err := os.Open(filepath.Join(repo, "core", "go.mod"))
	if err == nil {
		defer gm.Close()
		s := bufio.NewScanner(gm)
		for s.Scan() {
			if strings.Contains(s.Text(), enterprise) {
				v = append(v, "core/go.mod must not require enterprise")
			}
		}
	}
	return v, nil
}

func main() {
	repo := "."
	if len(os.Args) > 1 {
		repo = os.Args[1]
	}
	v, err := Check(repo)
	if err != nil {
		fmt.Fprintln(os.Stderr, "boundarycheck:", err)
		os.Exit(2)
	}
	for _, line := range v {
		fmt.Println("BOUNDARY VIOLATION:", line)
	}
	if len(v) > 0 {
		os.Exit(1)
	}
	fmt.Println("boundarycheck: open-core / enterprise boundary OK")
}
