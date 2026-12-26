package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMCPToolsOption(t *testing.T) {
	for args, want := range map[string]string{"": "", "--tools core": "core", "--tools=all": "all"} {
		var argv []string
		if args != "" {
			argv = []string{args}
			if args == "--tools core" {
				argv = []string{"--tools", "core"}
			}
		}
		options, err := parseMCPArgs(argv)
		if err != nil || options.Tools != want {
			t.Errorf("%q: tools=%q err=%v, want %q", args, options.Tools, err, want)
		}
	}
	for _, argv := range [][]string{{"--tools=read-only"}, {"--tools", "read-only"}, {"--persist-refresh=false", "--tools=read-only"}} {
		options, err := parseMCPArgs(argv)
		if err != nil || options.Tools != "read-only" {
			t.Errorf("%v: tools=%q err=%v, want read-only", argv, options.Tools, err)
		}
	}
	for _, argv := range [][]string{{"--tools"}, {"--tools", "some"}, {"--tools=none"}, {"--tools=read-only", "--persist-refresh"}, {"--persist-refresh", "--tools", "read-only"}} {
		if _, err := parseMCPArgs(argv); err == nil {
			t.Errorf("%v must be refused", argv)
		}
	}
}

// An explicit MCP or build path inside a project resolves to that project's
// root before guards, graph loading and session storage use it.
func TestExplicitSubdirectoryPathsUseTheProjectRoot(t *testing.T) {
	repo := t.TempDir()
	for name, data := range map[string]string{
		"go.mod":     "module example.test/mcproot\n\ngo 1.26\n",
		"main.go":    "package main\n\nfunc main() {}\n",
		"sub/sub.go": "package sub\n\nfunc Sub() {}\n",
		".git/HEAD":  "ref: refs/heads/main\n",
	} {
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sub := filepath.Join(repo, "sub")
	want, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	same := func(label, got string) {
		t.Helper()
		resolved, err := filepath.EvalSymlinks(got)
		if err != nil || resolved != want {
			t.Errorf("%s = %q, want project root %q", label, got, want)
		}
	}

	for _, command := range []string{"mcp", "build"} {
		same(command+" guard root", callerCommandRoot([]string{command, sub}))
	}
	options, err := parseMCPArgs([]string{sub})
	if err != nil {
		t.Fatal(err)
	}
	_, absRoot, _, err := prepareMCPGraphWithState(&options)
	if err != nil {
		t.Fatalf("prepare MCP graph: %v", err)
	}
	same("MCP graph root", absRoot)
}
