package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/search"
)

// TestReviewReadsDeletedDeclarationsFromTheBaseGraph checks that review
// lists each deleted declaration's former callers (and, for a constant, its
// referencing functions) and former tests from the HEAD graph, and that a
// declaration moved to another file is one moved change, not a deletion.
func TestReviewReadsDeletedDeclarationsFromTheBaseGraph(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/del\n\ngo 1.22\n")
	write("app/a.go", "package app\n\nconst Limit = 3\n\nfunc Old() int { return Limit }\n\nfunc Moved() int { return 1 }\n\nfunc Caller() int { return Old() + Moved() }\n")
	write("app/a_test.go", "package app\n\nimport \"testing\"\n\nfunc TestCaller(t *testing.T) { _ = Caller() }\n")
	git := func(args ...string) {
		runGitForJSONTest(t, root, append([]string{"-c", "user.name=gograph test", "-c", "user.email=gograph@example.invalid", "-c", "commit.gpgSign=false"}, args...)...)
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "base")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	write("app/a.go", "package app\n\nfunc Caller() int { return 2 + Moved() }\n")
	write("app/b.go", "package app\n\nfunc Moved() int { return 1 }\n")

	out, stderr, code := run("changes", "--git", "HEAD")
	if code != 0 || !strings.Contains(out, "[MOVED   ] example.com/del/app::Moved  (app/b.go:3, from app/a.go:7)") || strings.Contains(out, "[DELETED ] example.com/del/app::Moved") {
		t.Fatalf("a moved declaration is one moved change: code=%d out=%s err=%s", code, out, stderr)
	}

	out, stderr, code = run("review", "--uncommitted", "--json")
	if code != 0 {
		t.Fatalf("review: %s %s", out, stderr)
	}
	var envelope struct {
		Results search.ReviewResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatal(err)
	}
	deleted := map[string]search.DeletedDeclaration{}
	for _, entry := range envelope.Results.Deleted {
		deleted[entry.StableID] = entry
	}
	old, ok := deleted["example.com/del/app::Old"]
	if !ok || len(old.FormerCallers) != 1 || old.FormerCallers[0].Name != "Caller" || old.FormerCallers[0].Now != "changed" || len(old.FormerTests) != 1 || old.FormerTests[0] != "TestCaller" {
		t.Fatalf("a deleted function lists its former caller and test: %+v", envelope.Results.Deleted)
	}
	// The AST graph records no constant references, and says so.
	if limit := deleted["example.com/del/app::Limit"]; !strings.Contains(limit.Note, "precise build") {
		t.Fatalf("an AST graph notes that constant references need a precise build: %+v", limit)
	}
	if _, moved := deleted["example.com/del/app::Moved"]; moved {
		t.Fatalf("a moved declaration is not deleted: %+v", envelope.Results.Deleted)
	}
	text, _, _ := run("review", "--uncommitted")
	if !strings.Contains(text, "former user Caller (app/a.go:9): changed now") || !strings.Contains(text, "moved example.com/del/app::Moved from app/a.go:7 to app/b.go:3") {
		t.Fatalf("review text shows former users and the move: %s", text)
	}

	// With a precise working graph the HEAD graph is precise too, and a
	// deleted constant lists the function that referenced it.
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}
	releaseHeldRevisionLocks()
	for key := range revisionRoots {
		delete(revisionRoots, key)
	}
	out, stderr, code = run("review", "--uncommitted", "--json")
	if code != 0 {
		t.Fatalf("precise review: %s %s", out, stderr)
	}
	envelope.Results = search.ReviewResult{}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatal(err)
	}
	for _, entry := range envelope.Results.Deleted {
		if entry.StableID != "example.com/del/app::Limit" {
			continue
		}
		if len(entry.FormerCallers) != 1 || entry.FormerCallers[0].Name != "Old" || entry.FormerCallers[0].Now != "deleted" || entry.Note != "" {
			t.Fatalf("a deleted constant lists the function that referenced it: %+v", entry)
		}
		return
	}
	t.Fatalf("Limit is reported deleted: %+v", envelope.Results.Deleted)
}
