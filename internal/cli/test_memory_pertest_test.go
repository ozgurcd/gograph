package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ozgurcd/gograph/internal/testmemory"
)

func writePerTestFixture(t *testing.T, root string) {
	t.Helper()
	files := map[string]string{
		"go.mod": "module example.com/pt\n\ngo 1.22\n",
		"p/p.go": `package p

import "os/exec"

func Pure() int { return 1 }

func Spawn() error { return exec.Command("true").Run() }

type Runner struct{}

func (Runner) Run() error { return exec.Command("true").Run() }

type Doer interface{ Run() error }

func Use(d Doer) bool { return d != nil }

func Dial() error { return net() }

func net() error { return Spawn() }
`,
		"p/p_test.go": `package p

import "testing"

func TestPure(t *testing.T) { _ = Pure() }

func TestSpawn(t *testing.T) { _ = Spawn() }

func TestIndirect(t *testing.T) { _ = Dial() }

func TestHolds(t *testing.T) { _ = Use(Runner{}) }
`,
		"q/name.go": "package q\n\nconst Name = \"PT_\" + \"MODE\"\n",
		"q/q.go":    "package q\n\nimport \"os\"\n\nfunc Mode() string { return os.Getenv(Name) }\n",
		"q/q_test.go": `package q

import "testing"

func TestMode(t *testing.T) { _ = Mode() }
`,
		"r/r.go": `package r

import "os/exec"

var cmd = exec.Command("true")

func R() int { return 1 }
`,
		"r/r_test.go": `package r

import "testing"

func TestR(t *testing.T) { _ = R() }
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
	if _, stderr, code := runCLIParityInDir(t, root, func() int { return Run([]string{"build", ".", "--precise"}) }); code != 0 {
		t.Fatalf("build: %s", stderr)
	}
}

const perTestEvents = `{"Action":"pass","Package":"example.com/pt/p","Test":"TestPure"}
{"Action":"pass","Package":"example.com/pt/p","Test":"TestSpawn"}
{"Action":"pass","Package":"example.com/pt/p","Test":"TestIndirect"}
{"Action":"pass","Package":"example.com/pt/p","Test":"TestHolds"}
{"Action":"pass","Package":"example.com/pt/p"}
{"Action":"pass","Package":"example.com/pt/q","Test":"TestMode"}
{"Action":"pass","Package":"example.com/pt/q"}
{"Action":"pass","Package":"example.com/pt/r","Test":"TestR"}
{"Action":"pass","Package":"example.com/pt/r"}
`

func TestTestMemoryRefusesOnlyTestsThatReachUnseenInputs(t *testing.T) {
	t.Setenv(testmemory.DirEnv, t.TempDir())
	t.Setenv("PT_MODE", "")
	root := t.TempDir()
	writePerTestFixture(t, root)
	events := filepath.Join(t.TempDir(), "events.json")
	if err := os.WriteFile(events, []byte(perTestEvents), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	out, stderr, code := run("tests", "--record", events)
	if code != 0 {
		t.Fatalf("record: %s %s", out, stderr)
	}
	// p: only TestPure is remembered; the others reach exec.Command directly,
	// through a call path, or through a method of a type they construct.
	if !strings.Contains(out, "recorded 2 passed") {
		t.Fatalf("TestPure and TestMode are recorded: out=%s err=%s", out, stderr)
	}
	if !strings.Contains(stderr, "example.com/pt/p: 3 passed test(s) reach 2 call(s) the key cannot see: p/p.go:7 calls exec.Command; p/p.go:11 calls exec.Command") {
		t.Fatalf("every refusing call is named: %s", stderr)
	}
	// r: a package initializer starts a process, so no test is remembered.
	if !strings.Contains(stderr, "not recorded: example.com/pt/r (") || !strings.Contains(stderr, "r/r.go:5 calls exec.Command") {
		t.Fatalf("a package initializer refuses the whole package: %s", stderr)
	}

	out, stderr, code = run("tests", "Pure", "--format", "go-test", "--skip-passed")
	if code != 0 || !strings.Contains(stderr, "example.com/pt/p.TestPure") {
		t.Fatalf("TestPure is skipped: out=%s err=%s", out, stderr)
	}
	out, stderr, _ = run("tests", "Spawn", "--format", "go-test", "--skip-passed")
	if !strings.Contains(out, "TestIndirect|TestSpawn") || !strings.Contains(stderr, "2 of 2 selected test(s) in example.com/pt/p reach 2 call(s)") {
		t.Fatalf("tests that reach exec.Command run: out=%s err=%s", out, stderr)
	}
	if !strings.Contains(stderr, "0 of 1 package(s) without memory, 2 test(s) not remembered") {
		t.Fatalf("summary names the package total and unremembered tests: %s", stderr)
	}

	// q: os.Getenv(Name) with a constant from another file is keyed by name.
	_, stderr, _ = run("tests", "Mode", "--format", "go-test", "--skip-passed")
	if !strings.Contains(stderr, "example.com/pt/q.TestMode") {
		t.Fatalf("a constant env name is keyed, not refused: %s", stderr)
	}
	t.Setenv("PT_MODE", "other")
	out, _, _ = run("tests", "Mode", "--format", "go-test", "--skip-passed")
	if !strings.Contains(out, "example.com/pt/q") {
		t.Fatalf("a changed constant-named env var reruns the test: %s", out)
	}
}

func TestTestMemoryWithoutPreciseGraphRefusesWholePackage(t *testing.T) {
	t.Setenv(testmemory.DirEnv, t.TempDir())
	root := t.TempDir()
	writePerTestFixture(t, root)
	if _, stderr, code := runCLIParityInDir(t, root, func() int { return Run([]string{"build", "."}) }); code != 0 {
		t.Fatal(stderr)
	}
	events := filepath.Join(t.TempDir(), "events.json")
	if err := os.WriteFile(events, []byte(perTestEvents), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stderr, _ := runCLIParityInDir(t, root, func() int { return Run([]string{"tests", "--record", events}) })
	if !strings.Contains(stderr, "not recorded: example.com/pt/p (the graph is not built with --precise") {
		t.Fatalf("an AST graph cannot attribute calls to tests: %s", stderr)
	}
}

func TestTestsRunRecordsFinishedPackagesWhenStopped(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test")
	}
	t.Setenv(testmemory.DirEnv, t.TempDir())
	root := t.TempDir()
	files := map[string]string{
		"go.mod":                "module example.com/stop\n\ngo 1.22\n",
		"base/base.go":          "package base\n\nfunc Base() int { return 1 }\n",
		"fast/fast.go":          "package fast\n\nimport \"example.com/stop/base\"\n\nfunc F() int { return base.Base() }\n",
		"fast/fast_test.go":     "package fast\n\nimport \"testing\"\n\nfunc TestFast(t *testing.T) { _ = F() }\n",
		"slow/slow.go":          "package slow\n\nimport \"example.com/stop/base\"\n\nfunc S() int { return base.Base() }\n",
		"slow/slow_test.go":     "package slow\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestSlow(t *testing.T) { _ = S(); time.Sleep(10 * time.Minute) }\n",
		"broken/broken.go":      "package broken\n\nimport \"example.com/stop/base\"\n\nfunc B() int { return base.Base() }\n",
		"broken/broken_test.go": "package broken\n\nimport (\n\t\"testing\"\n\t\"time\"\n)\n\n// TestBroken fails after TestFast has finished.\nfunc TestBroken(t *testing.T) { _ = B(); time.Sleep(5 * time.Second); t.Fatal(\"broken\") }\n",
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
	if _, stderr, code := run("tests", "base.Base", "--max-time", "1m"); code == 0 || !strings.Contains(stderr, "add --run") {
		t.Fatalf("--max-time needs --run: %s", stderr)
	}
	start := time.Now()
	out, stderr, code := run("tests", "base.Base", "--run", "--stop-on-fail", "--go-flags", "-count=1")
	if code == 0 || !strings.Contains(stderr, "--stop-on-fail: example.com/stop/broken failed") || time.Since(start) > 5*time.Minute {
		t.Fatalf("the run stops after the failing package: code=%d out=%s err=%s", code, out, stderr)
	}
	if !strings.Contains(out, "recorded 1 passed and forgot 1 failed test(s)") {
		t.Fatalf("TestFast, finished before the stop, is recorded: out=%s err=%s", out, stderr)
	}
	out, stderr, _ = run("tests", "base.Base", "--format", "go-test", "--skip-passed", "--go-flags", "-count=1")
	if !strings.Contains(stderr, "example.com/stop/fast.TestFast") {
		t.Fatalf("the recorded pass is skipped next time: out=%s err=%s", out, stderr)
	}
	if err := os.Remove(filepath.Join(root, "broken", "broken_test.go")); err != nil {
		t.Fatal(err)
	}
	out, stderr, code = run("tests", "base.Base", "--run", "--max-time", "20s", "--go-flags", "-count=1")
	if code == 0 || !strings.Contains(stderr, "--max-time 20s elapsed") {
		t.Fatalf("--max-time stops the run: code=%d out=%s err=%s", code, out, stderr)
	}
}
