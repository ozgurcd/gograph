package cli

import (
	"strings"
	"testing"
)

// TestConversionUsersUnboundedMakeAndImpactCalls covers three fixes: a type
// conversion T(x) makes its function a user of T for test selection, the
// unbounded_make check reports make calls whose size is not a constant
// expression, and impact --calls keeps the upstream callers that also call a
// second function.
func TestConversionUsersUnboundedMakeAndImpactCalls(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":              "module example.com/c1\n\ngo 1.22\n",
		"slots/s.go":          "package slots\n\ntype Code string\n\nfunc (c Code) Error() string { return string(c) }\n\nfunc Fail() error { return Code(\"x\") }\n",
		"slots/s_test.go":     "package slots\n\nimport \"testing\"\n\nfunc TestFail(t *testing.T) { _ = Fail() }\n",
		"app/a.go":            "package app\n\nconst MaxFrame = 1 << 20\n\nfunc Read(n int, data []byte) {\n\t_ = make([]byte, MaxFrame)\n\t_ = make([]byte, len(data)*2)\n\t_ = make([]byte, n)\n}\n\nfunc leaf() {}\n\nfunc audit() {}\n\nfunc mid() { leaf() }\n\nfunc top() { mid(); audit() }\n\nfunc other() { mid() }\n",
		"gograph/checks.json": "{\"checks\": {\"unbounded_make\": \"warn\"}}\n",
	}
	for name, body := range files {
		writeBuildContextFixture(t, root, name, body)
	}
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}

	out, stderr, _ := run("tests", "example.com/c1/slots::Code", "--format", "go-test")
	if strings.TrimSpace(out) != "go test example.com/c1/slots" {
		t.Fatalf("a conversion makes its function a user of the type: %q %s", out, stderr)
	}

	out, stderr, _ = run("check")
	if !strings.Contains(out, "make([]byte, n) in Read") || strings.Contains(out, "MaxFrame)") || strings.Contains(out, "len(data)") {
		t.Fatalf("unbounded_make reports only the unbounded size: %s %s", out, stderr)
	}

	out, _, _ = run("impact", "leaf", "--calls", "audit")
	if !strings.Contains(out, "top — calls audit and is upstream of leaf") || strings.Contains(out, "other") {
		t.Fatalf("impact --calls keeps the upstream callers of leaf that call audit: %s", out)
	}
	if _, stderr, code := run("impact", "--uncommitted", "--calls", "audit"); code == 0 || !strings.Contains(stderr, "--calls filters the upstream callers of one symbol") {
		t.Fatalf("--calls needs a symbol: code=%d err=%s", code, stderr)
	}
}
