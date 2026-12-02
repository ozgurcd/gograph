package cli

import (
	"strings"
	"testing"
)

// TestReferencesThroughRegistriesTestFieldsAndTypeAssertions covers three
// missing references: a function stored in a package-level registry is
// reached by the tests that read the registry, precise field uses include
// _test.go files, and usages lists type assertions and type switch cases.
func TestReferencesThroughRegistriesTestFieldsAndTypeAssertions(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/refs\n\ngo 1.22\n",
		"app/app.go": `package app

type Client struct{ IdentityFile string }

func (c *Client) Path() string { return c.IdentityFile }

type check struct {
	name string
	run  func() error
}

func doctorSignals() error { return nil }

var doctorChecks = []check{{name: "signals", run: doctorSignals}}

func RunChecks() error {
	for _, c := range doctorChecks {
		if err := c.run(); err != nil {
			return err
		}
	}
	return nil
}

type GenHandler interface{ Gen() }

func IsGen(v any) bool { _, ok := v.(GenHandler); return ok }

func Kind(v any) string {
	switch v.(type) {
	case *Client, nil:
		return "client"
	}
	return ""
}
`,
		"app/app_test.go": `package app

import "testing"

func TestChecks(t *testing.T) { _ = RunChecks() }

func TestClientField(t *testing.T) {
	c := &Client{}
	c.IdentityFile = "x"
	_ = c.IdentityFile
}
`,
	}
	for name, body := range files {
		writeBuildContextFixture(t, root, name, body)
	}
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", ".", "--precise"); code != 0 {
		t.Fatal(stderr)
	}

	out, _, _ := run("usages", "Client.IdentityFile")
	if !strings.Contains(out, "write in TestClientField  (app/app_test.go:9)") || !strings.Contains(out, "read in TestClientField  (app/app_test.go:10)") || !strings.Contains(out, "read in (*Client).Path") {
		t.Fatalf("precise field uses include test files: %s", out)
	}
	if out, _, _ = run("usages", "Client.IdentityFile", "--no-tests"); strings.Contains(out, "app_test.go") {
		t.Fatalf("--no-tests drops test field uses: %s", out)
	}

	out, stderr, _ := run("tests", "doctorSignals", "--format", "go-test")
	if !strings.Contains(out, "-run '^(TestChecks)$'") {
		t.Fatalf("a registry entry is reached by the test that reads the registry: %s %s", out, stderr)
	}
	out, _, _ = run("tests", "doctorSignals", "--transitive")
	if !strings.Contains(out, "TestChecks -> example.com/refs/app::RunChecks -> example.com/refs/app::doctorChecks -> example.com/refs/app::doctorSignals") {
		t.Fatalf("the path names the registry variable: %s", out)
	}

	if out, _, _ = run("usages", "Client.IdentityFile"); !strings.Contains(out, "read in (*Client).Path") {
		t.Fatalf("field uses survive later commands: %s", out)
	}

	out, _, _ = run("usages", "GenHandler")
	if !strings.Contains(out, "[type_assertion] GenHandler — type assertion in IsGen") {
		t.Fatalf("usages lists a type assertion: %s", out)
	}
	if out, _, _ = run("usages", "Client"); !strings.Contains(out, "[type_switch] Client — type switch case in Kind") {
		t.Fatalf("usages lists a type switch case: %s", out)
	}
}
