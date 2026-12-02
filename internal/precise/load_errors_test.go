package precise

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

func TestPackageLoadErrorNamesPositionAndDependencyOrigin(t *testing.T) {
	base := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("dep/go.mod", "module example.com/dep\n\ngo 1.22\n")
	write("dep/unix/u.go", "package agy\n\nfunc F() {}\n")
	write("app/go.mod", "module example.com/app\n\ngo 1.22\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ../dep\n")
	write("app/main.go", "package main\n\nimport \"example.com/dep/unix\"\n\nfunc main() { unix.F() }\n")
	root := filepath.Join(base, "app")

	initial, err := packages.Load(&packages.Config{Mode: packages.LoadAllSyntax | packages.NeedModule, Dir: root}, "./...")
	if err != nil {
		t.Fatal(err)
	}
	loadErr := packageLoadErrorIn(initial, root, nil)
	if loadErr == nil {
		t.Fatal("a dependency declaring another package name must be reported")
	}
	message := loadErr.Error()
	for _, want := range []string{
		"main.go:3:8: example.com/app:",
		`"example.com/dep/unix" imported as agy`,
		`the files loaded for "example.com/dep/unix" declare package agy`,
		filepath.Join(base, "dep", "unix"),
		"outside the analyzed tree and the module cache",
		"replaced by ../dep",
		"loader environment: GOMODCACHE=",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("error lacks %q:\n%s", want, message)
		}
	}
}

func TestSourceLocationKind(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "work", "repo")
	cache := filepath.Join(string(filepath.Separator), "home", "u", "go", "pkg", "mod")
	cases := map[string]string{
		filepath.Join(root, "vendor", "golang.org", "x", "sys", "unix"): "the repository's vendor directory",
		filepath.Join(root, "internal", "x"):                            "inside the analyzed tree",
		filepath.Join(cache, "golang.org", "x", "sys@v0.1.0", "unix"):   "the module cache GOMODCACHE",
		filepath.Join(string(filepath.Separator), "elsewhere", "unix"):  "outside the analyzed tree and the module cache",
	}
	for dir, want := range cases {
		if got := sourceLocationKind(dir, root, cache); got != want {
			t.Errorf("sourceLocationKind(%s) = %q, want %q", dir, got, want)
		}
	}
	if !isRevisionTree(filepath.Join(string(filepath.Separator), "home", "u", ".cache", "gograph", "revs", "abc", "def")) || isRevisionTree(root) {
		t.Error("revision tree detection is wrong")
	}
}
