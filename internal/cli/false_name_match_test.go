package cli

import (
	"slices"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
)

const nameMatchLibrary = `package lib

import (
	"bytes"
	"io"
	"net"
)

type Bucket struct{ id int }

func (b *Bucket) String() string { return "bucket" }
func (b *Bucket) Close() error   { return nil }
func (b *Bucket) len() int       { return b.id }

// Lookup converts and measures; it calls no method of Bucket.
func Lookup(name []byte) int { return len(string(name)) }

func Chained() int { return open().len() }

func open() *Bucket { return &Bucket{} }

func Shut(c io.Closer) error { return c.Close() }

func Buffer() *bytes.Buffer { return &bytes.Buffer{} }

func Deferred() { defer open().Close() }

func Started() { b := open(); go b.String() }

func ShutLater(c io.Closer) { defer c.Close() }

// Bucket is neither a net.Listener nor a net.Conn.
func Listen() { l, _ := net.Listen("tcp", "127.0.0.1:0"); _ = l.Close() }

func Hang() { c, _ := net.Dial("tcp", "127.0.0.1:0"); defer c.Close() }

type first struct{}
type second struct{}

func (*first) Flush()  {}
func (*second) Flush() {}

func pick() any { return &second{} }
`

const nameMatchTests = `package lib

import (
	"net"
	"net/http"
	"testing"
)

func TestFlush(t *testing.T)     { pick().(http.Flusher).Flush() }
func TestDeferred(t *testing.T)  { Deferred() }
func TestStarted(t *testing.T)   { Started() }
func TestShutLater(t *testing.T) { ShutLater(&Bucket{}) }
func TestListen(t *testing.T)    { Listen() }
func TestHang(t *testing.T)      { Hang() }
func TestPipe(t *testing.T)      { c, _ := net.Pipe(); defer c.Close() }
func TestLookup(t *testing.T)  { _ = Lookup([]byte("x")) }
func TestBuffer(t *testing.T)  { b := Buffer(); _ = b.String() }
func TestConvert(t *testing.T) { _ = len(string([]byte("x"))) }
func TestString(t *testing.T)  { _ = open().String() }
func TestChained(t *testing.T) { _ = Chained() }
func TestShut(t *testing.T)    { _ = Shut(&Bucket{}) }
`

const nameMatchExternalTests = `package lib_test

import (
	"net/http/httptest"
	"testing"

	"example.com/names"
)

type writer struct{}

func (*writer) String() string { return helper() }

func helper() string { return "x" }

func TestServer(t *testing.T) { s := httptest.NewServer(nil); s.Close() }
func TestWriter(t *testing.T) { w := &writer{}; _ = w.String() }
func TestReal(t *testing.T)   { var b lib.Bucket; _ = b.String() }
`

// TestSelectionIgnoresCallsThatOnlyShareAName checks that a conversion, a
// builtin, a method of a type outside the repository and a test helper's
// method do not select tests for a repository method of a similar name, and
// that the tests calling that method are still selected.
func TestSelectionIgnoresCallsThatOnlyShareAName(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod": "module example.com/names\n\ngo 1.22\n", "lib.go": nameMatchLibrary,
		"lib_test.go": nameMatchTests, "external_test.go": nameMatchExternalTests,
	} {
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
	for _, test := range []struct {
		symbol string
		want   []string
		exact  []string
	}{
		{"(*Bucket).String", []string{"TestReal", "TestStarted", "TestString"}, []string{"TestReal", "TestStarted", "TestString"}},
		{"(*Bucket).Close", []string{"TestDeferred", "TestShut", "TestShutLater"}, []string{"TestDeferred"}},
		{"(*Bucket).len", []string{"TestChained"}, []string{"TestChained"}},
		{"(*writer).String", []string{"TestWriter"}, []string{"TestWriter"}},
		// Every method named Flush fits the interface.
		{"(*first).Flush", []string{"TestFlush"}, nil},
		{"(*second).Flush", []string{"TestFlush"}, nil},
		{"helper", []string{"TestWriter"}, []string{"TestWriter"}},
	} {
		if got, _ := templateSelection(g, "example.com/names::"+test.symbol, false, 0); !slices.Equal(got, test.want) {
			t.Errorf("%s: selected %v, want %v", test.symbol, got, test.want)
		}
		if got, _ := templateSelection(g, "example.com/names::"+test.symbol, true, 0); !slices.Equal(got, test.exact) {
			t.Errorf("%s: selected exactly %v, want %v", test.symbol, got, test.exact)
		}
	}
}

// TestASTSelectionMatchesNamesByCase checks the same without type
// information, where only the spelling tells a conversion from a method.
func TestASTSelectionMatchesNamesByCase(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	writeBuildContextFixture(t, root, "go.mod", "module example.com/names\n\ngo 1.22\n")
	writeBuildContextFixture(t, root, "lib.go", nameMatchLibrary)
	writeBuildContextFixture(t, root, "lib_test.go", nameMatchTests)
	g, err := BuildGraph(root)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := templateSelection(g, "example.com/names::(*Bucket).String", false, 0)
	if slices.Contains(got, "TestLookup") || slices.Contains(got, "TestConvert") || !slices.Contains(got, "TestString") {
		t.Errorf("a conversion to string is no call of String: selected %v", got)
	}
}
