package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/testmemory"
)

// A function literal stored in a package variable runs only when called, so
// only the tests that reach the variable are refused; a literal the
// initializer invokes runs for every test.
func TestTestMemoryHeldFunctionLiteralIsNotAnInitializer(t *testing.T) {
	t.Setenv(testmemory.DirEnv, t.TempDir())
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/hl\n\ngo 1.22\n",
		"h/h.go": `package h

import (
	"context"
	"os/exec"
)

var open = func(ctx context.Context, name string) error {
	return exec.CommandContext(ctx, "true", name).Run()
}

var table = map[string]func() error{
	"x": func() error { return exec.Command("true").Run() },
}

var holder = open

func Open(name string) error { return open(context.Background(), name) }

func Pure() int { return 1 }

func Via() error { return holder(context.Background(), "x") }

func Table() error { return table["x"]() }

type Opener struct{}

func (Opener) Go() error { return open(context.Background(), "y") }
`,
		"h/h_test.go": `package h

import "testing"

func TestPure(t *testing.T) { _ = Pure() }

func TestOpen(t *testing.T) { _ = Open("x") }

func TestVia(t *testing.T) { _ = Via() }

func TestTable(t *testing.T) { _ = Table() }

func TestMethod(t *testing.T) { _ = Opener{}.Go() }
`,
		"i/i.go": `package i

import "os/exec"

var out = func() string {
	b, _ := exec.Command("true").Output()
	return string(b)
}()

func I() int { return len(out) }
`,
		"i/i_test.go": `package i

import "testing"

func TestI(t *testing.T) { _ = I() }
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
	events := filepath.Join(t.TempDir(), "events.json")
	body := `{"Action":"pass","Package":"example.com/hl/h","Test":"TestPure"}
{"Action":"pass","Package":"example.com/hl/h","Test":"TestOpen"}
{"Action":"pass","Package":"example.com/hl/h","Test":"TestVia"}
{"Action":"pass","Package":"example.com/hl/h","Test":"TestTable"}
{"Action":"pass","Package":"example.com/hl/h","Test":"TestMethod"}
{"Action":"pass","Package":"example.com/hl/h"}
{"Action":"pass","Package":"example.com/hl/i","Test":"TestI"}
{"Action":"pass","Package":"example.com/hl/i"}
`
	if err := os.WriteFile(events, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := run("tests", "--record", events)
	if code != 0 {
		t.Fatalf("record: %s %s", out, stderr)
	}
	if !strings.Contains(out, "recorded 1 passed") {
		t.Fatalf("only TestPure is recorded: out=%s err=%s", out, stderr)
	}
	if strings.Contains(stderr, "not recorded: example.com/hl/h (") {
		t.Fatalf("a held literal is not a package initializer: %s", stderr)
	}
	if !strings.Contains(stderr, "example.com/hl/h: 4 passed test(s) reach") {
		t.Fatalf("the tests that reach the held literals are refused: %s", stderr)
	}
	if !strings.Contains(stderr, "not recorded: example.com/hl/i (") || !strings.Contains(stderr, "package initializer") {
		t.Fatalf("an invoked literal refuses the whole package: %s", stderr)
	}
}

// A repository type named like a standard library type (T, as in
// testing.T) is not matched by test signatures that name the library type.
func TestTestMemoryLibraryQualifiedTypeIsNotARepositoryType(t *testing.T) {
	t.Setenv(testmemory.DirEnv, t.TempDir())
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/qt\n\ngo 1.22\n",
		"t/t.go": `package t

import "os/exec"

type T struct{}

func (T) Run() error { return exec.Command("true").Run() }

func Pure() int { return 1 }
`,
		"t/t_test.go": `package t

import "testing"

func TestPure(t *testing.T) { _ = Pure() }

func TestRun(t *testing.T) { _ = T{}.Run() }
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
	events := filepath.Join(t.TempDir(), "events.json")
	body := `{"Action":"pass","Package":"example.com/qt/t","Test":"TestPure"}
{"Action":"pass","Package":"example.com/qt/t","Test":"TestRun"}
{"Action":"pass","Package":"example.com/qt/t"}
`
	if err := os.WriteFile(events, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := run("tests", "--record", events)
	if code != 0 || !strings.Contains(out, "recorded 1 passed") || !strings.Contains(stderr, "1 passed test(s) reach") {
		t.Fatalf("TestPure is remembered, TestRun is refused: out=%s err=%s", out, stderr)
	}
}
