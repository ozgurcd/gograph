package cli

import (
	"strings"
	"testing"
)

// Coding agents often read only the start of help output, so the per-command
// help stays short and points to topic pages that hold the full reference.
func TestHelpTopicsHoldDetailsAndCommandHelpStaysShort(t *testing.T) {
	run := func(args ...string) string {
		out, stderr, code := runCLIParityInDir(t, t.TempDir(), func() int { return Run(args) })
		if code != 0 {
			t.Fatalf("%v: code=%d err=%s", args, code, stderr)
		}
		return out
	}
	tests := run("tests", "--help")
	if lines := strings.Count(tests, "\n"); lines > 60 {
		t.Errorf("tests --help is %d lines; keep it under 60 and move detail to a topic", lines)
	}
	if !strings.Contains(tests, "gograph tests --uncommitted --skip-passed --run") || !strings.Contains(tests, "gograph help test-memory") {
		t.Errorf("tests --help must show the recommended command and the topic:\n%s", tests)
	}
	memory := run("help", "test-memory")
	for _, want := range []string{"RUN THIS", "FLAGS", "REFUSALS", "--trust-env", "sql.Open", "httptest", "OUTPUT", "GOGRAPH_TEST_MEMORY_DIR", "no test to run"} {
		if !strings.Contains(memory, want) {
			t.Errorf("help test-memory lacks %q", want)
		}
	}
	caches := run("help", "caches")
	for _, want := range []string{"GOGRAPH_CACHE_DIR", "GOGRAPH_CACHE_MAX", "GOGRAPH_BUILD_WAIT", "GOGRAPH_REVS_DIR", "GOGRAPH_REVS_MAX", "GOGRAPH_MAX_ARTIFACT_BYTES", "go.work"} {
		if !strings.Contains(caches, want) {
			t.Errorf("help caches lacks %q", want)
		}
	}
	head := strings.Join(strings.SplitN(run("help"), "\n", 40)[:39], "\n")
	if !strings.Contains(head, "gograph help test-memory") || !strings.Contains(head, "gograph help caches") {
		t.Errorf("the first screen of help must name the topics:\n%s", head)
	}
	if size := len(run("help")); size > 62*1024 {
		t.Errorf("full help is %d bytes; keep detail in topics", size)
	}
}
