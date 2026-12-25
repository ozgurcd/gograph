package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
)

// TestQueryRefreshesGraphOfEarlierAnalysis checks that a query rebuilds a
// graph an earlier gograph version wrote although no source file changed, and
// leaves a current graph and one of a later version alone.
func TestQueryRefreshesGraphOfEarlierAnalysis(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	writeBuildContextFixture(t, root, "go.mod", "module example.com/outdated\n\ngo 1.22\n")
	writeBuildContextFixture(t, root, "app.go", "package app\n\nfunc Target() {}\n\nfunc Caller() { Target() }\n")
	query := func() string {
		t.Helper()
		_, stderr, code := runCLIParityInDir(t, root, func() int { return Run([]string{"callers", "Target"}) })
		if code != 0 {
			t.Fatalf("callers: exit %d: %s", code, stderr)
		}
		return stderr
	}
	if _, stderr, code := runCLIParityInDir(t, root, func() int { return Run([]string{"build", "."}) }); code != 0 {
		t.Fatalf("build: exit %d: %s", code, stderr)
	}
	if stderr := query(); strings.Contains(stderr, "rebuilt") {
		t.Fatalf("a current graph was rebuilt: %s", stderr)
	}
	// setVersion rewrites the recorded analysis version in place, keeping size
	// and time, so the sidecar still describes the graph.
	setVersion := func(name string, version int) {
		t.Helper()
		path := filepath.Join(root, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		recorded := regexp.MustCompile(`("analysis_cache_version": ?)\d+`)
		if !recorded.Match(data) {
			t.Fatalf("%s records no analysis version", name)
		}
		data = recorded.ReplaceAll(data, fmt.Appendf(nil, "${1}%d", version))
		if err := os.WriteFile(path, data, info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	for _, sidecar := range []bool{true, false} {
		for version, wantRebuild := range map[int]bool{graph.CurrentAnalysisCacheVersion - 1: true, graph.CurrentAnalysisCacheVersion + 1: false} {
			setVersion(graphFile, version)
			if sidecar {
				setVersion(graphMetaFile, version)
			} else if err := os.Remove(filepath.Join(root, graphMetaFile)); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			stderr := query()
			if got := strings.Contains(stderr, "written by an earlier gograph version"); got != wantRebuild {
				t.Errorf("analysis version %d, sidecar %v: rebuilt = %v, want %v: %s", version, sidecar, got, wantRebuild, stderr)
			}
		}
	}
}
