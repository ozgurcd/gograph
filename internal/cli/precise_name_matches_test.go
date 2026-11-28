package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreciseGraphsDoNotMatchCallsByNameAlone(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/names\n\ngo 1.22\n",
		// mem.Store has a method Key; mem.Record has a field Key.
		"mem/mem.go": `package mem

type Store struct{}

func (Store) Key() string { return "k" }

type Record struct{ Key string }

func Open() Store { return Store{} }

func Keys(records []Record) []string {
	var keys []string
	for _, record := range records {
		keys = append(keys, record.Key)
	}
	return keys
}
`,
		"other/other.go": "package other\n\nfunc Open() int { return 1 }\n",
		"other/other_test.go": `package other

import "testing"

func TestOther(t *testing.T) { _ = Open() }
`,
		"use/use.go": "package use\n\nimport \"example.com/names/other\"\n\nfunc U() int { return other.Open() }\n",
		"use/use_test.go": `package use

import "testing"

func TestUse(t *testing.T) { _ = U() }
`,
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
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}
	// A field read passed as an argument is not a call of the method Key.
	if out, _, _ := run("callers", "mem/mem.go:Store.Key"); strings.Contains(out, "Keys") {
		t.Fatalf("the field read record.Key is not a caller of Store.Key: %s", out)
	}
	// other.Open() calls other's Open, never mem's.
	if out, _, _ := run("tests", "example.com/names/mem::Open", "--transitive"); strings.Contains(out, "TestUse") || strings.Contains(out, "TestOther") {
		t.Fatalf("calls of other.Open are not tests of mem.Open: %s", out)
	}
	if out, _, _ := run("tests", "example.com/names/other::Open", "--transitive"); !strings.Contains(out, "TestUse") || !strings.Contains(out, "TestOther") {
		t.Fatalf("other.Open keeps its tests: %s", out)
	}
	// A function value passed as an argument keeps its edge.
	if err := os.WriteFile(filepath.Join(root, "use", "apply.go"), []byte("package use\n\nimport \"example.com/names/other\"\n\nfunc apply(f func() int) int { return f() }\n\nfunc A() int { return apply(other.Open) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}
	if out, _, _ := run("callers", "example.com/names/other::Open"); !strings.Contains(out, "A — calls other.Open") {
		t.Fatalf("a function value reference stays an edge: %s", out)
	}
}
