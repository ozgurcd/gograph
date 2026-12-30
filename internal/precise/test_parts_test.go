package precise_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/cli"
	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/precise"
)

var partsProject = map[string]string{
	"go.mod": "module example.com/parts\n\ngo 1.26\n",
	"parts.go": `package parts

import (
	"os"
	"strings"
	"text/template"
)

type Doer interface{ Do(name string) string }

type Real struct{ Prefix string }

func (r *Real) Do(name string) string { return r.Prefix + strings.ToUpper(name) }

type Box[T any] struct{ Value T }

func (b Box[T]) Get() T { return b.Value }

func Convert[T, U any](value T, by func(T) U) U { return by(value) }

func Use(d Doer) string { return d.Do("x") }

func Read(key string) string { return os.Getenv(key) }

func Render(text string, data any) string {
	var out strings.Builder
	_ = template.Must(template.New("t").Parse(text)).Execute(&out, data)
	return out.String()
}

func (r *Real) Title() string { return r.Prefix }

var Default = &Real{Prefix: "d"}
`,
	"a_test.go": `package parts

import (
	"errors"
	"os"
	str "strings"
	"testing"
)

type fake struct{ calls int }

func (f *fake) Do(string) string { f.calls++; return "fake" }

func (f *fake) unnamed(int, ...string) { f.Do("u") }

func (*fake) unused(int, ...string) {}

func (f *fake) mixed(_ int, _ string, more ...string) (count int) {
	count = f.calls + len(more)
	return
}

type list[T any] struct{ items []T }

func (l *list[T]) add(item T) { l.items = append(l.items, item) }

func each[T any](items []T, do func(T)) {
	for _, item := range items {
		do(item)
	}
}

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func TestUse(t *testing.T) {
	type local struct{ Real }
	held := &local{Real{Prefix: str.ToLower("P")}}
	for _, doer := range []Doer{&fake{}, held, Default} {
		if Use(doer) == "" {
			t.Fatal(errors.New("empty"))
		}
	}
	l := &list[Box[int]]{}
	l.add(Box[int]{Value: 1})
	each(l.items, func(b Box[int]) { _ = b.Get() })
loop:
	for {
		switch v := any(held).(type) {
		case Doer:
			v.Do("y")
			break loop
		}
	}
}

func TestTemplate(t *testing.T) { _ = Render("{{.Title}}", Default) }
`,
	"b_test.go": `package parts

import (
	"testing"
	. "strings"
)

func TestDot(t *testing.T) { _ = Default.Do(TrimSpace(" x ")) }

func TestEnv(t *testing.T) { _ = lookup("PARTS_B", nil) }

var table = []struct{ do func(string) string }{{Default.Do}, {(&fake{}).Do}}
`,
	"c_test.go": `package parts

import (
	"os"
	"testing"
)

func lookup(key string, get func(string) string) string {
	if get == nil {
		get = os.Getenv
	}
	return get(key)
}

func TestConvert(t *testing.T) {
	_ = Convert(3, func(n int) string { return Default.Do("n") })
	_ = (&fake{}).mixed(1, "a", "b")
	for _, c := range table {
		c.do("z")
	}
}
`,
	"x_test.go": `package parts_test

import (
	"testing"

	"example.com/parts"
)

type outside struct{}

func (outside) Do(name string) string { return name }

func TestOutside(t *testing.T) {
	_ = parts.Use(outside{})
	_ = parts.Read("PARTS_X")
	_ = parts.Box[*parts.Real]{Value: parts.Default}.Get().Do("q")
}
`,
}

// partsGraph builds the project and returns its graph without what names the
// run, and its build metadata.
func partsGraph(t *testing.T, files map[string]string) (records, build map[string]any) {
	t.Helper()
	t.Setenv("GOGRAPH_CACHE_DIR", "off")
	root := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := cli.Run([]string{"build", root, "--precise"}); code != 0 {
		t.Fatalf("build exited with %d", code)
	}
	data, err := os.ReadFile(filepath.Join(root, ".gograph", "graph.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &records); err != nil {
		t.Fatal(err)
	}
	build = records["build"].(map[string]any)
	delete(records, "build")
	delete(records, "generated_at")
	delete(records, "root")
	return records, build
}

func TestPartsOfATestPackageGiveTheSameGraph(t *testing.T) {
	whole, build := partsGraph(t, partsProject)
	if build["test_call_resolution"] != "typed_complete" {
		t.Fatalf("the project does not type-check: %v", build)
	}
	defer precise.SplitAllTests()()
	parts, build := partsGraph(t, partsProject)
	if build["test_call_resolution"] != "typed_complete" {
		t.Fatalf("the parts do not type-check: %v", build)
	}
	for name := range whole {
		if !reflect.DeepEqual(whole[name], parts[name]) {
			t.Errorf("%s differ:\nwhole %v\nparts %v", name, whole[name], parts[name])
		}
	}
}

func TestPartsOfATestPackageKeepItsErrors(t *testing.T) {
	defer precise.SplitAllTests()()
	for name, test := range map[string]struct{ file, message string }{
		"unused import":   {"package parts\n\nimport (\n\t\"bytes\"\n\t\"testing\"\n)\n\nfunc TestD(t *testing.T) { _ = Default.Do(\"d\") }\n", "\"bytes\" imported and not used"},
		"unused variable": {"package parts\n\nimport \"testing\"\n\nfunc TestD(t *testing.T) { _ = Default.Do(\"d\"); x := 1 }\n", "declared and not used: x"},
		"unknown name":    {"package parts\n\nimport \"testing\"\n\nfunc TestD(t *testing.T) { _ = Default.Do(\"d\"); missing() }\n", "undefined: missing"},
		"missing return":  {"package parts\n\nimport \"testing\"\n\nfunc number() int { }\n\nfunc TestD(t *testing.T) { _ = Default.Do(\"d\") }\n", "missing return"},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"d_test.go": test.file}
			for name, content := range partsProject {
				files[name] = content
			}
			records, build := partsGraph(t, files)
			if build["test_call_resolution"] != "typed_partial" {
				t.Errorf("the resolution is %v, want typed_partial", build["test_call_resolution"])
			}
			if text, _ := json.Marshal(build["warnings"]); !strings.Contains(strings.ReplaceAll(string(text), `\"`, `"`), test.message) {
				t.Errorf("the warnings do not hold %q: %s", test.message, text)
			} else if !strings.Contains(string(text), "reported 1 problem(s)") {
				t.Errorf("want this problem only: %s", text)
			}
			resolved := false
			var g graph.Graph
			if text, err := json.Marshal(records); err != nil {
				t.Fatal(err)
			} else if err := json.Unmarshal(text, &g); err != nil {
				t.Fatal(err)
			}
			for _, edge := range g.TestEdges {
				resolved = resolved || edge.File == "d_test.go" && edge.TargetSymbolID == "example.com/parts::(*Real).Do"
			}
			if !resolved {
				t.Error("the call before the error is lost")
			}
		})
	}
}
