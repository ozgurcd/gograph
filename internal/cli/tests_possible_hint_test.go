package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A type whose method satisfies a common interface is a possible target of
// every call through that interface; the selection says how much of it rests
// on such paths and what --exact-only keeps.
func TestTestsSelectionNamesPossibleOnlyMatches(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/ph\n\ngo 1.22\n",
		"a/a.go": `package a

type Code string

const Missing Code = "missing"

func (c Code) Error() string { return string(c) }

func Lookup() Code { return Missing }
`,
		"a/a_test.go": `package a

import "testing"

func TestLookup(t *testing.T) { _ = Lookup() }
`,
		"d/d.go": `package d

func Message(err error) string { return err.Error() }
`,
		"d/d_test.go": `package d

import (
	"errors"
	"testing"
)

func TestMessage(t *testing.T) { _ = Message(errors.New("x")) }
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
		t.Fatalf("build: %s", stderr)
	}
	out, stderr, code := run("tests", "example.com/ph/a::Missing", "--format", "go-test")
	if code != 0 || !strings.Contains(out, "go test example.com/ph/a") {
		t.Fatalf("the constant selects its user's test: out=%s err=%s", out, stderr)
	}
	if strings.Contains(stderr, "possible matches only") {
		t.Fatalf("an exact selection has no possible-match note: %s", stderr)
	}
	out, stderr, code = run("tests", "example.com/ph/a::Code", "--format", "go-test")
	if code != 0 || !strings.Contains(out, "go test example.com/ph/d") {
		t.Fatalf("interface dispatch selects the caller's test: out=%s err=%s", out, stderr)
	}
	if !strings.Contains(stderr, "note: 2 of 2 selected test(s) in 2 package(s) are possible matches only") || !strings.Contains(stderr, "--exact-only keeps none") {
		t.Fatalf("the note names the possible-only share: %s", stderr)
	}
	_, stderr, _ = run("tests", "example.com/ph/a::Code", "--format", "go-test", "--exact-only")
	if strings.Contains(stderr, "possible matches only") {
		t.Fatalf("--exact-only prints no possible-match note: %s", stderr)
	}
}
