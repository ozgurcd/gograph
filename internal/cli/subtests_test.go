package cli

import (
	"strings"
	"testing"
)

// TestSubtestsAreFoundAndSelectable checks that literal t.Run subtests are
// indexed (nested ones with their full path, names rewritten like go test),
// found by query, listed by query --path, and selectable one at a time.
func TestSubtestsAreFoundAndSelectable(t *testing.T) {
	root := t.TempDir()
	writeBuildContextFixture(t, root, "go.mod", "module example.com/sub\n\ngo 1.22\n")
	writeBuildContextFixture(t, root, "app/a.go", "package app\n\nfunc Phase(n int) int { return n }\n")
	writeBuildContextFixture(t, root, "app/a_test.go", `package app

import "testing"

func TestPhases(t *testing.T) {
	t.Run("PRIVATEMIX", func(t *testing.T) {
		t.Run("inner case", func(t *testing.T) { _ = Phase(1) })
	})
	for _, name := range []string{"dyn"} {
		t.Run(name, func(t *testing.T) {})
	}
}
`)
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	out, _, _ := run("query", "inner")
	if !strings.Contains(out, "[subtest] TestPhases/PRIVATEMIX/inner_case") || !strings.Contains(out, "-run '^TestPhases$/^PRIVATEMIX$/^inner_case$'") {
		t.Fatalf("query finds a nested subtest with its run pattern: %s", out)
	}
	if out, _, _ = run("query", "--path", "app/a_test.go"); !strings.Contains(out, "TestPhases/PRIVATEMIX ") {
		t.Fatalf("query --path lists a file's subtests: %s", out)
	}
	out, stderr, code := run("tests", "TestPhases/PRIVATEMIX/inner case", "--format", "go-test")
	if code != 0 || strings.TrimSpace(out) != "go test example.com/sub/app -run '^TestPhases$/^PRIVATEMIX$/^inner_case$'" {
		t.Fatalf("one subtest is selectable: code=%d out=%q err=%s", code, out, stderr)
	}
	if _, stderr, code = run("tests", "TestPhases/nope", "--format", "go-test"); code == 0 || !strings.Contains(stderr, "recorded subtests: PRIVATEMIX, PRIVATEMIX/inner_case") || !strings.Contains(stderr, "1 t.Run call(s) with a computed name") {
		t.Fatalf("an unknown subtest lists the recorded ones: code=%d err=%s", code, stderr)
	}
}
