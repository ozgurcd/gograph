package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/gitenv"
)

func sourceGraphFixture(t *testing.T) (string, func(args ...string) (string, string, int)) {
	t.Helper()
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/light\n\ngo 1.22\n")
	writeTestFile(t, filepath.Join(root, "p", "p.go"), "package p\n\n// T is a type.\ntype T struct {\n\tName string // the name\n}\n\nfunc (t *T) Run() int { return helper() }\n\nfunc helper() int { return 1 }\n")
	writeTestFile(t, filepath.Join(root, "q", "q.go"), "package q\n\nfunc helper() int { return 2 }\n")
	writeTestFile(t, filepath.Join(root, "p", "tagged.go"), "//go:build specialcase\n\npackage p\n\nfunc Tagged() {}\n")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	return root, run
}

// The sidecars never change an answer, an error or a hint.
func TestSourceAnswersMatchWithAndWithoutSidecars(t *testing.T) {
	root, run := sourceGraphFixture(t)
	queries := [][]string{
		{"T"}, {"T.Run"}, {"T.Name"}, {"t.run"}, {"helper"}, {"helper", "--package", "q"}, {"p/p.go:helper"},
		{"p/p.go"}, {"p.go"}, {"p/p.go:8"}, {"p/p.go:1-3"}, {"p.go:1-3"}, {"p/p.go", "--lines", "3-6"},
		{"T", "--lines", "4-5"}, {"T", "--head", "1"}, {"p/p.go:900-901"}, {"p/p.go:3-1"},
		{"Tagged"}, {"p/tagged.go"}, {"p/tagged.go:1-3"}, {"p/tagged.go:Tagged"},
		{"Missing"}, {"p/missing.go:1-3"}, {"../outside.go:1-3"}, {"T", "T.Run"}, {"T", "Missing", "q/q.go:1-1"},
	}
	type answer struct {
		out, stderr string
		code        int
	}
	collect := func() []answer {
		var answers []answer
		for _, query := range queries {
			for _, flags := range [][]string{nil, {"--json"}, {"--no-refresh"}} {
				out, stderr, code := run(append(append([]string{"source"}, query...), flags...)...)
				answers = append(answers, answer{out, stderr, code})
			}
		}
		return answers
	}
	light := collect()
	if err := os.Remove(filepath.Join(root, graphMetaFile)); err != nil {
		t.Fatal(err)
	}
	for i, full := range collect() {
		if light[i] != full {
			t.Errorf("source %v (variant %d)\nwith sidecars: %+v\nfull graph:    %+v", queries[i/3], i%3, light[i], full)
		}
	}
}

// Commands that skip members of graph.json answer exactly as with all of it,
// including cursors, which cover the whole graph.
func TestPartialGraphAnswersMatchFullGraph(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/partial\n\ngo 1.22\n")
	writeTestFile(t, filepath.Join(root, "p", "p.go"), `package p

import "os"

// Limit is shared.
var Limit = 3

type Runner interface{ Run(string) int }

type T struct{ Name string }

func (t *T) Run(id string) int { t.Name = id; return helper(id) }

func helper(id string) int {
	if id == os.Getenv("SKIP") {
		return Limit
	}
	return len(id)
}

func Start(r Runner) int { return r.Run("start") + helper("x") }

func New() *T { return &T{Name: "n"} }

func Open() (*os.File, error) { return os.Open(clean(os.Getenv("FILE"))) }

func clean(name string) string { return name + ".txt" }
`)
	writeTestFile(t, filepath.Join(root, "p", "p_test.go"), `package p

import "testing"

func TestRun(t *testing.T) {
	if Start(New()) == 0 {
		t.Fatal("zero", Limit)
	}
}
`)
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "base"}} {
		command := exec.Command("git", append([]string{"-C", root}, args...)...)
		command.Env = gitenv.Clean(os.Environ())
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	writeTestFile(t, filepath.Join(root, "p", "extra.go"), "package p\n\nfunc Extra() int { return helper(\"extra\") }\n")
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}
	var queries [][]string
	for _, name := range []string{"helper", "T.Run", "Run", "T", "T.Name", "Limit", "Runner", "Missing", "p/p.go:helper"} {
		for _, command := range []string{"query", "node", "callers", "callees", "impact", "usages", "plan", "context", "explore", "strings"} {
			queries = append(queries, []string{command, name})
		}
	}
	queries = append(queries,
		[]string{"query", "p", "--limit", "2"}, []string{"callers", "helper", "--limit", "1"}, []string{"strings", "start"},
		[]string{"callers", "helper", "--depth", "3"}, []string{"callees", "Start", "--depth", "3"}, []string{"callers", "helper", "--mermaid"},
		[]string{"impact", "--uncommitted"}, []string{"plan", "--uncommitted"}, []string{"plan", "helper", "--with-context"},
		[]string{"stale"}, []string{"stale", "--tags", "other"}, []string{"tests", "helper"}, []string{"tests", "helper", "--transitive"},
		[]string{"tests", "--uncommitted", "--format", "go-test"}, []string{"review", "--uncommitted"}, []string{"review", "--since", "HEAD"},
		[]string{"flow"}, []string{"flow", "--no-tests", "--sink", "filesystem"})
	collect := func() []string {
		var answers []string
		for _, query := range queries {
			for _, flags := range [][]string{nil, {"--json"}} {
				out, stderr, code := run(append(append([]string(nil), query...), flags...)...)
				answers = append(answers, fmt.Sprintf("code=%d\nout=%s\nstderr=%s", code, out, stderr))
			}
		}
		return answers
	}
	partial := collect()
	if err := os.Remove(filepath.Join(root, graphMetaFile)); err != nil {
		t.Fatal(err)
	}
	for i, full := range collect() {
		if partial[i] != full {
			t.Errorf("%v (json=%v)\npartial graph: %s\nfull graph:    %s", queries[i/2], i%2 == 1, partial[i], full)
		}
	}
}

// Members a query does not need are not decoded: here the calls are unusable
// while the graph's size and modification time are unchanged.
func TestQueriesSkipUnneededGraphMembers(t *testing.T) {
	root, run := sourceGraphFixture(t)
	path := filepath.Join(root, graphFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, meta := loadGraphMetaSections(root)
	if meta == nil || meta.Sections["calls"].Length == 0 {
		t.Fatalf("the sidecar locates the calls: %+v", meta)
	}
	calls := meta.Sections["calls"]
	copy(data[calls.Offset:], bytes.Repeat([]byte("x"), int(calls.Length)))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"source", "T.Run"}, {"source", "p/p.go:1-3"}, {"node", "T.Run"}} {
		if out, stderr, code := run(args...); code != 0 || !strings.Contains(out, "p/p.go") {
			t.Errorf("%v: code=%d out=%q stderr=%q", args, code, out, stderr)
		}
	}
	if _, _, code := run("callers", "T.Run"); code == 0 {
		t.Error("callers must read the (unusable) calls")
	}
}

// An unchanged build gives an index of an older version its section offsets
// without rewriting graph.json.
func TestUnchangedBuildAddsMissingSections(t *testing.T) {
	root, run := sourceGraphFixture(t)
	before, err := os.Stat(filepath.Join(root, graphFile))
	if err != nil {
		t.Fatal(err)
	}
	_, meta := loadGraphMetaSections(root)
	want := meta.Sections
	meta.Sections = nil
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, graphMetaFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := run("node", "T"); code != 0 {
		t.Fatalf("an index without sections still answers: %s", stderr)
	}
	if out, stderr, code := run("build", "."); code != 0 || !strings.Contains(out, "nothing written") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	_, meta = loadGraphMetaSections(root)
	if meta == nil || !reflect.DeepEqual(meta.Sections, want) {
		t.Fatalf("sections = %+v, want %+v", meta, want)
	}
	after, err := os.Stat(filepath.Join(root, graphFile))
	if err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("graph.json was rewritten (%v)", err)
	}
}

// A stale graph is still rebuilt from the full previous graph, and a later
// full query sees every record.
func TestSourceRefreshesStaleGraphInFull(t *testing.T) {
	root, run := sourceGraphFixture(t)
	writeTestFile(t, filepath.Join(root, "q", "q.go"), "package q\n\nfunc renamed() int { return 3 }\n")
	out, stderr, code := run("source", "q/q.go:3-3")
	if code != 0 || !strings.Contains(out, "renamed") || !strings.Contains(stderr, "rebuilt the stale graph") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if out, stderr, code := run("callers", "p/p.go:helper"); code != 0 || !strings.Contains(out, "Run") {
		t.Fatalf("calls of unchanged files must survive the refresh: code=%d out=%q stderr=%q", code, out, stderr)
	}
	writeTestFile(t, filepath.Join(root, "q", "q.go"), "package q\n\nfunc again() int { return 3 }\n")
	if _, stderr, _ := run("source", "T.Run", "--no-refresh"); !strings.Contains(stderr, "graph is stale") {
		t.Fatalf("the stale warning is kept: %q", stderr)
	}
}
