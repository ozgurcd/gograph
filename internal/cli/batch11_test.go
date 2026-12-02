package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/session"
)

// TestSkeletonFilesUsagesOfValuesLinesHintAndAuditFailures covers: skeleton
// with several files, usages of a variable not matching a parameter of the
// same name, a type matched case-sensitively, the --lines refusal naming a
// per-declaration selector, and session audits listing failed commands.
func TestSkeletonFilesUsagesOfValuesLinesHintAndAuditFailures(t *testing.T) {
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
	write("go.mod", "module example.com/b11\n\ngo 1.22\n")
	write("app/a.go", "package app\n\nimport \"errors\"\n\nvar ErrUnavailable = errors.New(\"unavailable\")\n\nfunc Check(errUnavailable bool) error {\n\tif errUnavailable {\n\t\treturn ErrUnavailable\n\t}\n\treturn nil\n}\n\nfunc First() int {\n\treturn 1\n}\n\nfunc Second() int {\n\treturn 2\n}\n")
	write("app/cfg.go", "package app\n\ntype Config struct{}\n\nfunc Use(config int) int { return config }\n\nfunc Real(c Config) Config { return c }\n")
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}

	out, stderr, code := run("skeleton", "app/a.go", "app/cfg.go")
	if code != 0 || !strings.Contains(out, "// app/a.go") || !strings.Contains(out, "// app/cfg.go") || !strings.Contains(out, "func Real(c Config)") {
		t.Fatalf("skeleton prints every file: code=%d out=%s err=%s", code, out, stderr)
	}
	if _, stderr, code = run("skeleton", "app/a.go", "nope.go"); code == 0 || !strings.Contains(stderr, "1 of 2 files failed: nope.go") {
		t.Fatalf("a failed file fails the command naming it: code=%d err=%s", code, stderr)
	}

	if out, _, _ = run("usages", "ErrUnavailable"); strings.Contains(out, "param type") {
		t.Fatalf("a variable is not matched against parameter names: %s", out)
	}
	if out, _, _ = run("usages", "Config"); strings.Contains(out, "::Use") || !strings.Contains(out, "::Real") {
		t.Fatalf("a type is matched case-sensitively: %s", out)
	}

	if _, stderr, _ = run("source", "First", "Second", "--lines", "1-17"); !strings.Contains(stderr, "use selectors such as app/a.go:18-20") {
		t.Fatalf("the --lines refusal names a per-declaration selector: %s", stderr)
	}

	created, stderr, code := run("session", "create", "--intention", "audit check")
	if code != 0 {
		t.Fatalf("session create: %s", stderr)
	}
	id := ""
	for _, field := range strings.Fields(created + " " + stderr) {
		if strings.HasPrefix(field, "session_") {
			id = strings.TrimRight(field, ".,")
			break
		}
	}
	if id == "" {
		t.Fatalf("no session id in: %s %s", created, stderr)
	}
	run("source", "Nope", "--intention", "try", "--session-id", id)
	out, _, _ = run("session", "audit", id, "--json")
	var report session.AuditReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("audit json: %v: %s", err, out)
	}
	if len(report.FailedCommands) != 1 || !strings.Contains(report.FailedCommands[0], "source Nope (intention: try)") {
		t.Fatalf("the audit names the failed command: %+v", report.FailedCommands)
	}
}
