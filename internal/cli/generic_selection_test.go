package cli

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
)

// genericLibrary runs Flag with boolValue itself. Every other type argument
// is only used by the tests, as in a library whose users choose them.
const genericLibrary = `package gen

import "strings"

type Value interface{ Get() string }

type Creator[T any, C any] interface {
	Create(T, C) Value
	Render(T) string
}

type Flag[T any, C any, V Creator[T, C]] struct {
	value  T
	config C
}

func (f *Flag[T, C, V]) String() string { return f.assertion() + f.variable() + f.methodValue() }

func (f *Flag[T, C, V]) assertion() string {
	var v V
	if r, ok := v.Create(f.value, f.config).(interface{ RenderAsserted(T) string }); ok {
		return r.RenderAsserted(f.value)
	}
	return ""
}

func (f *Flag[T, C, V]) variable() string {
	var v V
	return v.Render(f.value)
}

func (f *Flag[T, C, V]) methodValue() string {
	var v V
	render := v.Render
	return render(f.value)
}

type NoConfig struct{}

type boolValue struct{}

func (boolValue) Create(bool, NoConfig) Value { return boolValue{} }
func (boolValue) Render(bool) string          { return boolHelper() }
func (boolValue) RenderAsserted(bool) string  { return "" }
func (boolValue) Get() string                 { return "" }
func boolHelper() string                      { return "" }

func Default() string { return (&Flag[bool, NoConfig, boolValue]{}).String() }

type MapBase[T any, C any, V Creator[T, C]] struct{ entry V }

func (m MapBase[T, C, V]) Create(map[string]T, C) Value { return &m }
func (m MapBase[T, C, V]) Render(values map[string]T) string {
	var all []string
	for _, value := range values {
		all = append(all, m.entry.Render(value))
	}
	return strings.Join(all, ",")
}
func (m *MapBase[T, C, V]) RenderAsserted(map[string]T) string { return "" }
func (m *MapBase[T, C, V]) Get() string                        { return "" }

type textValue struct{}

func (textValue) Create(string, NoConfig) Value { return nil }
func (textValue) Render(string) string          { return "" }

type TextMap = MapBase[string, NoConfig, textValue]
type TextMapFlag = Flag[map[string]string, NoConfig, TextMap]

// decoy fits the constraint of Flag, but nothing uses it as a type argument.
type decoy struct{}

func (decoy) Create(bool, NoConfig) Value { return nil }
func (decoy) Render(bool) string          { return "" }
func (decoy) RenderAsserted(bool) string  { return "" }

// stranger only shares method names.
type stranger struct{}

func (stranger) Render() string            { return "" }
func (stranger) RenderAsserted(int) string { return "" }

type loader[T any] interface {
	*T
	Load()
}

func Fill[T any, P loader[T]]() T {
	var value T
	P(&value).Load()
	return value
}

func FillAll[T any, P loader[T]](n int) (all []T) {
	for range n {
		all = append(all, Fill[T, P]())
	}
	return all
}

type item struct{ n int }

func (i *item) Load() { i.n++ }

type Box[T any] struct{ value T }

func (b *Box[T]) Load() { var zero T; b.value = zero }

type Putter[T any] interface{ Put(T) }

func PutAll[T any](p Putter[T], values ...T) {
	for _, value := range values {
		p.Put(value)
	}
}

type Store[T any] struct{ all []T }

func (s *Store[T]) Put(value T) { s.all = append(s.all, value) }

type intStore struct{}

func (*intStore) Put(int) {}

type runner interface{ Run() }

func Execute(r runner) { r.Run() }

type plainRunner struct{}

func (plainRunner) Run() {}

func ExecutePlain() { Execute(plainRunner{}) }

type Task[T any] struct{ value T }

func (*Task[T]) Run() {}

type unusedTask[T any] struct{ value T }

func (*unusedTask[T]) Run() {}

// testedRunner is unexported, and only a test puts it in an interface.
type testedRunner struct{}

func (testedRunner) Run() {}

// wrapper embeds the interface it implements.
type wrapper struct{ runner }

func Wrap(r runner) { Execute(wrapper{r}) }

func calledByFake() {}

func Convert(text string, convert func(string) int) int { return convert(text) }

func parse[T any](string) T { var zero T; return zero }

type Named[T any] struct{ value T }

func (*Named[T]) Direct() {}

type other struct{}

func (other) Direct() {}
`

const genericTests = `package gen

import "testing"

func TestDefault(t *testing.T)    { _ = Default() }
func TestTextMap(t *testing.T)    { _ = (&TextMapFlag{}).String() }
func TestFillItem(t *testing.T)   { _ = Fill[item]() }
func TestFillBoxes(t *testing.T)  { _ = FillAll[Box[string]](2) }
func TestPutStore(t *testing.T)   { PutAll[string](&Store[string]{}, "a") }
func TestPutInt(t *testing.T)     { PutAll[int](&intStore{}, 1) }
func TestRunPlain(t *testing.T)   { ExecutePlain() }
func TestRunTask(t *testing.T)    { Execute(&Task[int]{}) }
func TestRunTested(t *testing.T)  { Execute(testedRunner{}) }
func TestUnrelated(t *testing.T)  {}
func TestDirect(t *testing.T)     { (&Named[item]{}).Direct() }

type fakeRunner struct{}

func (fakeRunner) Run()           { calledByFake() }
func TestRunFake(t *testing.T)    { Execute(fakeRunner{}) }
func TestConvert(t *testing.T)    { _ = Convert("1", parse[int]) }

func helper[V interface{ Render(string) string }]() string { var v V; return v.Render("") }
func TestInTestCode(t *testing.T) { _ = helper[textValue]() }
`

func genericFixture(t *testing.T, more map[string]string) *graph.Graph {
	t.Helper()
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	files := map[string]string{"go.mod": "module example.com/gen\n\ngo 1.24\n", "lib.go": genericLibrary, "lib_test.go": genericTests}
	maps.Copy(files, more)
	for name, body := range files {
		writeBuildContextFixture(t, root, name, body)
	}
	g, err := buildPreciseGraph(root)
	if err != nil {
		skipCoverageCacheFallback(t, g)
		t.Fatalf("buildPreciseGraph: %v", err)
	}
	if got := g.Build.EffectivePrecision(); got != graph.PrecisionPrecise {
		t.Fatalf("precision = %s, want precise", got)
	}
	return g
}

// TestSelectionFollowsTypeParameters checks calls whose target depends on a
// type argument. The tests that instantiate the generic code with a type are
// selected for its methods, as possible, and a type that merely fits, or
// shares a method name, selects nothing.
func TestSelectionFollowsTypeParameters(t *testing.T) {
	g := genericFixture(t, nil)
	flags := []string{"TestDefault", "TestTextMap"}
	runners := []string{"TestRunFake", "TestRunPlain", "TestRunTask", "TestRunTested"}
	for _, test := range []struct {
		name, method string
		want         []string
	}{
		{"type parameter variable, type argument through an alias", "(MapBase).Render", flags},
		{"interface that uses a type parameter", "(*MapBase).RenderAsserted", flags},
		{"type argument of a type argument", "(textValue).Render", []string{"TestDefault", "TestInTestCode", "TestTextMap"}},
		{"instantiated by production code", "(boolValue).RenderAsserted", flags},
		{"function called by such a method", "boolHelper", flags},
		{"pointer receiver", "(*item).Load", []string{"TestFillBoxes", "TestFillItem"}},
		{"pointer receiver of a generic type, through two generic functions", "(*Box).Load", []string{"TestFillBoxes", "TestFillItem"}},
		{"named generic interface", "(*Store).Put", []string{"TestPutInt", "TestPutStore"}},
		{"plain type behind a generic interface", "(*intStore).Put", []string{"TestPutInt", "TestPutStore"}},
		{"generic type behind a plain interface", "(*Task).Run", runners},
		{"unexported type that only a test puts in an interface", "(testedRunner).Run", runners},
		{"function called by a fake declared in a test file", "calledByFake", runners},
		{"type that fits but is never a type argument", "(decoy).Render", nil},
		{"type with a fitting method that is never a type argument", "(stranger).Render", nil},
		{"same name, other signature", "(stranger).RenderAsserted", nil},
		{"generic type nothing instantiates", "(*unusedTask).Run", nil},
	} {
		got := selectedTests(g, "example.com/gen::"+test.method, false)
		if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, test.want) {
			t.Errorf("%s: %s selects %v, want %v", test.name, test.method, names, test.want)
		}
		for name, resolution := range got {
			if resolution != "possible" {
				t.Errorf("%s: %s is %s, want possible", test.name, name, resolution)
			}
		}
	}
	if got := selectedTests(g, "example.com/gen::parse", true); len(got) != 1 || got["TestConvert"] != "exact" {
		t.Errorf("an instantiated function passed as a value selects %v, want exactly TestConvert", got)
	}
	if got := selectedTests(g, "example.com/gen::(*Named).Direct", true); len(got) != 1 || got["TestDirect"] != "exact" {
		t.Errorf("a direct call on a type with a type argument of a package selects %v, want exactly TestDirect", got)
	}
	for _, call := range g.Calls {
		if call.CalleeSymbolID == "" && strings.HasSuffix(call.CalleeRaw, ".Render") && call.Resolution != graph.CallResolutionFuncValue {
			t.Errorf("%s:%d: call of %s is left to name matching", call.File, call.Line, call.CalleeRaw)
		}
	}
}

// TestSelectionReportsOutsideGenericCode checks generic code of another
// module: it can call the methods its constraint requires of a type argument,
// and gograph does not see where.
func TestSelectionReportsOutsideGenericCode(t *testing.T) {
	g := genericFixture(t, map[string]string{
		"go.mod":     "module example.com/gen\n\ngo 1.24\n\nrequire example.com/out v0.0.0\n\nreplace example.com/out => ./out\n",
		"out/go.mod": "module example.com/out\n\ngo 1.24\n",
		"out/out.go": `package out

type Ranked interface{ Rank() int }

func Highest[T Ranked](values ...T) (best T) {
	for _, value := range values {
		if value.Rank() > best.Rank() {
			best = value
		}
	}
	return best
}

type Queue[T Ranked] struct{ all []T }

func (q *Queue[T]) Push(value T) { q.all = append(q.all, value); _ = value.Rank() }
`,
		"use/use.go": `package use

import "example.com/out"

type Card int

func (c Card) Rank() int { return int(c) }

type Job int

func (j Job) Rank() int { return int(j) }

func Best() Card { return out.Highest(Card(1), Card(2)) }

func Enqueue() { new(out.Queue[Job]).Push(1) }
`,
		"use/use_test.go": "package use\n\nimport \"testing\"\n\nfunc TestBest(t *testing.T) { _ = Best() }\nfunc TestEnqueue(t *testing.T) { Enqueue() }\n",
	})
	for method, place := range map[string]string{"(Card).Rank": "out.Highest", "(Job).Rank": "out.Queue.Push"} {
		id := "example.com/gen/use::" + method
		got := search.NewSnapshot(g).SelectTests(id, []search.SelectionInput{{StableID: id, Name: id}}, false)
		if got.Status != "partial" || len(got.Unfollowed) != 1 || !strings.Contains(got.Unfollowed[0].Reason, place) || got.Unfollowed[0].UnselectedTests != 1 {
			t.Errorf("%s: status %q, unfollowed %+v; want partial naming %s", method, got.Status, got.Unfollowed, place)
		}
	}
}

// TestSelectionReportsUnresolvedTypeParameters checks that a call through a
// type parameter is reported when the type arguments cannot all be known: a
// test package that does not compile may hold more of them.
func TestSelectionReportsUnresolvedTypeParameters(t *testing.T) {
	g := genericFixture(t, map[string]string{
		"open/open.go": `package open

type shower[T any] interface {
	Name() string
	Show(T) string
}

func Show[T any, V shower[T]](v V, value T) string { return v.Show(value) }

type Known struct{}

func (Known) Name() string    { return "" }
func (Known) Show(int) string { return "" }

type Other struct{}

func (Other) Show(int) string { return "" }
`,
		"open/open_test.go":   "package open\n\nimport \"testing\"\n\nfunc TestShow(t *testing.T) { _ = Show(broken{}, 1) }\n",
		"other/other_test.go": "package other\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) {}\n",
		"other/other.go":      "package other\n",
	})
	selection := func(id string) search.TestSelection {
		return search.NewSnapshot(g).SelectTests(id, []search.SelectionInput{{StableID: id, Name: id}}, false)
	}
	got := selection("example.com/gen/open::(Known).Show")
	if got.Status != "partial" || len(got.Unfollowed) != 1 {
		t.Fatalf("status %q, unfollowed %+v; want partial with one place", got.Status, got.Unfollowed)
	}
	if place := got.Unfollowed[0]; place.Kind != graph.UnfollowedGeneric || place.File != "open/open.go" || place.Line != 8 || !strings.Contains(place.Reason, "type parameter") {
		t.Errorf("unexpected place %+v", place)
	}
	if got := selection("example.com/gen/open::(Other).Show"); got.Status != "complete" {
		t.Errorf("a method that does not fit the constraint: status %q %+v", got.Status, got.Unfollowed)
	}
}
