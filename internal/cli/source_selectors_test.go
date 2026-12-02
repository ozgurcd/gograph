package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceSelectorRequests(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":        "module example.com/srcsel\n\ngo 1.22\n",
		"s/store.go":    "package s\n\nimport \"os/exec\"\n\ntype Store struct{}\n\nfunc (Store) checkpoint() int { return 1 }\n\nfunc (Store) Checkpoint() int {\n\treturn 2\n}\n\ntype Other struct{}\n\nfunc (Other) Flush() error { return exec.Command(\"true\").Run() }\n",
		"s/run_stub.go": "//go:build ignore_me\n\npackage s\n\nfunc stub() {}\n",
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
	// file.go:LINE prints the declaration holding the line.
	if out, stderr, code := run("source", "s/store.go:10"); code != 0 || !strings.Contains(out, "s/store.go:10 is in example.com/srcsel/s::(Store).Checkpoint") || !strings.Contains(out, "return 2") {
		t.Fatalf("file.go:LINE: code=%d out=%s err=%s", code, out, stderr)
	}
	// An exact-case name wins over a name differing only by case.
	if out, stderr, code := run("source", "Store.checkpoint"); code != 0 || !strings.Contains(out, "return 1") || strings.Contains(out, "return 2") {
		t.Fatalf("exact case wins: code=%d out=%s err=%s", code, out, stderr)
	}
	if out, _, code := run("identity", "Store.Checkpoint"); code != 0 || strings.Contains(out, "ambiguous") {
		t.Fatalf("identity prefers the exact case: %s", out)
	}
	// A method on the wrong receiver names the receiver that has it.
	if _, stderr, code := run("source", "Store.Flush"); code == 0 || !strings.Contains(stderr, "Flush is a method of Other") {
		t.Fatalf("wrong receiver: %s", stderr)
	}
	// usages of a called function points at callers.
	if out, _, _ := run("usages", "os/exec::Command"); !strings.Contains(out, "is a called function, not a type. gograph callers") {
		t.Fatalf("usages of a function: %s", out)
	}
	// usages of a repository function or method names its kind and callers.
	if out, _, _ := run("usages", "Store.Checkpoint"); !strings.Contains(out, "is a function or method") || !strings.Contains(out, "gograph callers Store.Checkpoint") {
		t.Fatalf("usages of a method: %s", out)
	}
	if out, _, _ := run("usages", "NoSuchName"); !strings.Contains(out, "no declaration matches") {
		t.Fatalf("usages of an unknown name: %s", out)
	}
	// A file left out by build constraints is printed from disk, whole or
	// by range, labelled inactive; a name inside it prints its declaration.
	if out, stderr, code := run("source", "s/run_stub.go"); code != 0 || !strings.Contains(out, "s/run_stub.go:1-5: inactive (") || !strings.Contains(out, "func stub() {}") {
		t.Fatalf("an excluded file is printed: code=%d out=%s err=%s", code, out, stderr)
	}
	if out, stderr, code := run("source", "s/run_stub.go:5-5"); code != 0 || !strings.Contains(out, "s/run_stub.go:5-5") || strings.Contains(out, "package s") {
		t.Fatalf("a range of an excluded file is printed: code=%d out=%s err=%s", code, out, stderr)
	}
	if out, stderr, code := run("source", "s/run_stub.go:stub"); code != 0 || !strings.Contains(out, "inactive: ") || !strings.Contains(out, "func stub() {}") {
		t.Fatalf("a name in an excluded file prints its inactive declaration: code=%d out=%s err=%s", code, out, stderr)
	}
}
