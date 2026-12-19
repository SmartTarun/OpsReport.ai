package server

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// The console's scripts are classic scripts sharing one global scope: two
// top-level const/let/class declarations of the same name stop the second
// file from loading at all ("Identifier has already been declared").
func TestConsoleScriptsDoNotRedeclareGlobals(t *testing.T) {
	decl := regexp.MustCompile(`(?m)^(?:const|let|class|function|async function)\s+([A-Za-z_$][\w$]*)`)
	seen := map[string]string{}
	files, err := fs.Glob(consoleFS, "console/*.js")
	if err != nil || len(files) == 0 {
		t.Fatalf("no console scripts: %v", err)
	}
	for _, f := range files {
		raw, err := fs.ReadFile(consoleFS, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range decl.FindAllStringSubmatch(string(raw), -1) {
			name := m[1]
			if prev, ok := seen[name]; ok && prev != f {
				t.Errorf("%s declares %q, already declared in %s", strings.TrimPrefix(f, "console/"), name, strings.TrimPrefix(prev, "console/"))
			}
			seen[name] = f
		}
	}
}
