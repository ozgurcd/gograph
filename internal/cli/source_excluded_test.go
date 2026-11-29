package cli

import "testing"

func TestFileNameGOOSNamesThePlatformOfAFileSuffix(t *testing.T) {
	for file, want := range map[string]string{
		"p/run_linux.go":            "linux",
		"p/run_windows_amd64.go":    "windows",
		"p/run_darwin_test.go":      "darwin",
		"p/run_service_stub.go":     "",
		"p/linux.go":                "",
		"p/run_stub_linux_arm64.go": "linux",
		"p/run_js_wasm.go":          "js",
	} {
		if got := fileNameGOOS(file); got != want {
			t.Errorf("fileNameGOOS(%q) = %q, want %q", file, got, want)
		}
	}
}
