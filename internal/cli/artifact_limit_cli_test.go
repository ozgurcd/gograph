package cli_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestArtifactLimitOverrideAndInvalidEnv(t *testing.T) {
	binary := buildTestBinary(t)

	raised := exec.Command(binary, "--help")
	raised.Env = append(os.Environ(), "GOGRAPH_MAX_ARTIFACT_BYTES=2GiB")
	output, err := raised.CombinedOutput()
	if err != nil {
		t.Fatalf("help with 2GiB ceiling: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "Artifacts over 2 GiB are rejected before allocation") {
		t.Fatalf("help did not report the raised ceiling:\n%s", output)
	}

	invalid := exec.Command(binary, "version")
	invalid.Env = append(os.Environ(), "GOGRAPH_MAX_ARTIFACT_BYTES=9GiB")
	output, err = invalid.CombinedOutput()
	if err == nil {
		t.Fatalf("invalid ceiling unexpectedly succeeded:\n%s", output)
	}
	if !strings.Contains(string(output), "GOGRAPH_MAX_ARTIFACT_BYTES") {
		t.Fatalf("invalid ceiling error does not name the variable:\n%s", output)
	}
}
