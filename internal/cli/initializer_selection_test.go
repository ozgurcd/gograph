package cli

import (
	"maps"
	"slices"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
)

// TestSelectionFollowsPackageInitializers checks that a changed constant or
// variable that another declaration is made from selects the tests of that
// declaration's users.
func TestSelectionFollowsPackageInitializers(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod": "module example.com/made\n\ngo 1.24\n",
		"lib.go": `package made

import "regexp"

const pattern = "^a$"

var matcher = regexp.MustCompile(pattern)

func Match(s string) bool { return matcher.MatchString(s) }

const (
	base  = 2
	twice = base * 2
)

var table = []int{twice, 1}

func Sum() int { return table[0] }

func Base() int { return base }

const size = 4

type block [size]byte

func Blank() block { return block{} }

const shared = 1

type left struct{}
type right struct{}

func (left) Get() int  { return shared }
func (right) Get() int { return 0 }

const lonely = 1

var unused = lonely

func Other() {}
`,
		"lib_test.go": `package made

import "testing"

func TestMatch(t *testing.T) { _ = Match("a") }
func TestSum(t *testing.T)   { _ = Sum() }
func TestBase(t *testing.T)  { _ = Base() }
func TestBlank(t *testing.T) { _ = Blank() }
func TestOther(t *testing.T) { Other() }
func TestLeft(t *testing.T)  { _ = left{}.Get() }
func TestRight(t *testing.T) { _ = right{}.Get() }
`,
	} {
		writeBuildContextFixture(t, root, name, body)
	}
	g, err := buildPreciseGraph(root)
	if err != nil || g.Build.EffectivePrecision() != graph.PrecisionPrecise {
		t.Fatalf("buildPreciseGraph: %v", err)
	}
	for name, want := range map[string][]string{
		"pattern": {"TestMatch"},
		"base":    {"TestBase", "TestSum"},
		"twice":   {"TestSum"},
		"size":    {"TestBlank"},
		"shared":  {"TestLeft"}, // two methods of the file are named Get
	} {
		if got := slices.Sorted(maps.Keys(selectedTests(g, "example.com/made::"+name, false))); !slices.Equal(got, want) {
			t.Errorf("%s selects %v, want %v", name, got, want)
		}
	}
	id := "example.com/made::lonely"
	if got := search.NewSnapshot(g).SelectTests(id, []search.SelectionInput{{StableID: id, Name: id}}, false); got.Status != "partial" || len(got.Unselected) != 1 {
		t.Errorf("a constant no function reads: status %q, unselected %+v; want partial", got.Status, got.Unselected)
	}
}
