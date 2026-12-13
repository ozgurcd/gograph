package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ozgurcd/gograph/internal/search"
)

// The sidecar answers a no-op build only for the graph.json it describes.
func TestGraphMetaAnswersNoOpBuildsOnlyForItsGraph(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/meta\n\ngo 1.22\n")
	writeTestFile(t, filepath.Join(root, "p", "p.go"), "package p\n\nfunc P() int { return 1 }\n")
	writeTestFile(t, filepath.Join(root, "p", "tagged.go"), "//go:build specialcase\n\npackage p\n\nfunc Tagged() {}\n")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	meta := loadGraphMeta(abs)
	if meta == nil || len(meta.Files) == 0 || meta.Build == nil {
		t.Fatalf("a build writes a usable sidecar: %+v", meta)
	}
	data, err := os.ReadFile(filepath.Join(abs, graphMetaFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"lines":`) || meta.Files[0].ContentDigest == "" || meta.Files[0].Path == "" {
		t.Fatal("active files should retain freshness data without line counts")
	}
	if len(meta.InactiveFiles) != 1 || search.Stale(meta, abs).IsStale {
		t.Fatal("the sidecar alone must recognize unchanged inactive files")
	}
	if out, stderr, code := run("build", "."); code != 0 || !strings.Contains(out, "nothing written") {
		t.Fatalf("an unchanged build writes nothing: out=%s err=%s", out, stderr)
	}

	// Another graph.json (here: a different modification time) invalidates it.
	graphPath := filepath.Join(abs, graphFile)
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(graphPath, later, later); err != nil {
		t.Fatal(err)
	}
	if loadGraphMeta(abs) != nil {
		t.Fatal("a sidecar of another graph.json is used")
	}
	if out, stderr, code := run("build", "."); code != 0 || !strings.Contains(out, "nothing written") {
		t.Fatalf("without a usable sidecar the full graph still answers: out=%s err=%s", out, stderr)
	}

	// A source change is a rebuild, which refreshes the sidecar.
	writeTestFile(t, filepath.Join(root, "p", "p.go"), "package p\n\nfunc P() int { return 2 }\n")
	if out, stderr, code := run("build", "."); code != 0 || strings.Contains(out, "nothing written") {
		t.Fatalf("a changed source rebuilds: out=%s err=%s", out, stderr)
	}
	if loadGraphMeta(abs) == nil {
		t.Fatal("a rebuild writes a fresh sidecar")
	}
}
