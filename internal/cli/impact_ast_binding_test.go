package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImpactOnASTGraphsBindsSharedNamesByGoScoping(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/scope\n\ngo 1.22\n",
		"a/a.go": "package a\n\nfunc load() int { return 1 }\n\nfunc InA() int { return load() }\n\nfunc Load() int { return 1 }\n",
		"b/b.go": "package b\n\nfunc load() int { return 2 }\n\nfunc InB() int { return load() }\n\nfunc Load() int { return 2 }\n",
		"c/c.go": "package c\n\nimport \"example.com/scope/a\"\n\nfunc UsesA() int { return a.Load() + a.InA() }\n\nfunc Top() int { return UsesA() }\n",
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		out, stderr, code := runCLIParityInDir(t, root, func() int { return Run(args) })
		if code != 0 {
			t.Fatalf("%v: %s", args, stderr)
		}
		return out
	}
	run("build", ".")
	// A bare call binds to the caller's own package, transitively.
	out := run("impact", "a/a.go:load")
	for _, want := range []string{"InA", "UsesA", "Top"} {
		if !strings.Contains(out, "[impact] "+want+" ") {
			t.Errorf("impact of a.load must reach %s: %s", want, out)
		}
	}
	if strings.Contains(out, "InB") {
		t.Errorf("b's bare load() call must not bind to a.load: %s", out)
	}
	if out = run("impact", "b/b.go:load"); !strings.Contains(out, "[impact] InB ") || strings.Contains(out, "InA") || strings.Contains(out, "UsesA") {
		t.Errorf("impact of b.load reaches only b's callers: %s", out)
	}
	// pkg.Name binds through the import of that package only.
	if out = run("impact", "a/a.go:Load"); !strings.Contains(out, "[impact] UsesA ") || !strings.Contains(out, "[impact] Top ") {
		t.Errorf("a.Load() from c binds to a.Load: %s", out)
	}
	if out = run("impact", "b/b.go:Load"); strings.Contains(out, "UsesA") {
		t.Errorf("a.Load() from c must not bind to b.Load: %s", out)
	}
	// AST bindings are possible evidence, so --exact-only keeps them out.
	if out = run("impact", "a/a.go:load", "--exact-only"); strings.Contains(out, "InA") {
		t.Errorf("--exact-only excludes name-bound AST evidence: %s", out)
	}
}
