package precise

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
)

// TestReportsFailuresRecognizesAssertions checks that assertion helpers of
// any library are recognized by what they take, not by name.
func TestReportsFailuresRecognizesAssertions(t *testing.T) {
	const source = `package helper

import "testing"

type reporter interface{ Errorf(format string, args ...any) }
type logger interface {
	Errorf(format string, args ...any)
	Warnf(format string, args ...any)
}
type named interface{ Name() string }

type Checker struct{ testing.TB }
type Assertions struct{ t reporter }
type Encoder struct{ out any }

func Equal(t reporter, want, got any)      {}
func (c *Checker) Assert(got any)          {}
func (a *Assertions) Equal(want, got any)  {}
func Log(l logger, value any)              {}
func Describe(n named, value any)          {}
func (e *Encoder) Encode(value any)        {}

var _ *testing.T
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "helper.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}}
	pkg, err := (&types.Config{Importer: importer.ForCompiler(fset, "source", nil)}).Check("example.com/helper", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	var testingT types.Type
	for _, imported := range pkg.Imports() {
		if imported.Path() == "testing" {
			testingT = types.NewPointer(imported.Scope().Lookup("T").Type())
		}
	}
	got := map[string]bool{}
	for _, object := range info.Defs {
		if function, ok := object.(*types.Func); ok && function.Exported() && function.Name() != "Name" && function.Name() != "Errorf" {
			got[functionLabel(function)] = reportsFailures(function, testingT)
		}
	}
	for label, want := range map[string]bool{
		"helper.Equal": true, "helper.Checker.Assert": true, "helper.Assertions.Equal": true,
		"helper.Log": false, "helper.Describe": false, "helper.Encoder.Encode": false,
	} {
		if value, ok := got[label]; !ok || value != want {
			t.Errorf("%s: %v (declared %v), want %v", label, value, ok, want)
		}
	}
}
