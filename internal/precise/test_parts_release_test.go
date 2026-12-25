package precise

import (
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"weak"

	"golang.org/x/tools/go/packages"
)

// A type declared or written in a function refers to its checker, and that to
// the type information of the whole part. Such types are kept for later.
func TestAReleasedPartOfATestPackageIsFreed(t *testing.T) {
	defer SplitAllTests()()
	root := writePreciseFixture(t, "example.com/release", "release.go", "package release\n")
	for name, content := range map[string]string{
		"a_test.go": "package release\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\ttype held interface{ Do(held interface{ Name() string }) }\n\tvar value held\n\t_ = value\n}\n",
		"b_test.go": "package release\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) { t.Log() }\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	loader, listed, err := listPackages(&packages.Config{Context: t.Context(), Dir: root, Tests: true}, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	loader.settled = &settledBodies{}
	var held []types.Type
	var files []weak.Pointer[ast.File]
	for _, pkg := range listed {
		if pkg.ForTest == "" {
			continue
		}
		loader.check([]*packages.Package{pkg})
		for part := range loader.parts(pkg) {
			for _, object := range part.TypesInfo.Defs {
				if object != nil {
					held = append(held, object.Type())
				}
			}
			if part != pkg {
				for _, file := range part.Syntax {
					files = append(files, weak.Make(file))
				}
			}
			releasePart(part)
		}
		if len(pkg.Errors) > 0 {
			t.Fatal(pkg.Errors)
		}
	}
	if len(files) != 2 || len(held) == 0 {
		t.Fatalf("checked %d files in parts, want 2", len(files))
	}
	for range 3 {
		runtime.GC()
	}
	for _, file := range files {
		if file.Value() != nil {
			t.Error("the syntax of a released part is still in memory")
		}
	}
	runtime.KeepAlive(held)
	runtime.KeepAlive(listed)
}
