package graph

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unsafe"
)

func compactFixture() *Graph {
	g := &Graph{}
	var functions []FlowFunction
	for i := range 40 {
		id := fmt.Sprintf("example.com/p::F%d", i)
		file := fmt.Sprintf("f%d.go", i%3)
		g.Symbols = append(g.Symbols, SymbolNode{ID: id, Name: fmt.Sprintf("F%d", i), PackageName: "p", File: file})
		g.Calls = append(g.Calls, CallEdge{CallerSymbolID: id, CalleeRaw: "p.F1", CalleeSymbolID: "example.com/p::F1", File: file, Line: i})
		g.TestEdges = append(g.TestEdges, TestEdge{TestFunc: "TestF", Target: "F1", TargetSymbolID: "example.com/p::F1", File: file})
		g.FieldUses = append(g.FieldUses, FieldUse{TypeName: "T", Package: "example.com/p", Field: "x", File: file})
		g.VariableUses = append(g.VariableUses, VariableUse{SymbolID: "example.com/p::V", Name: "V", File: file})
		functions = append(functions, FlowFunction{ID: id, Name: fmt.Sprintf("F%d", i), File: file, Facts: []FlowFact{{Kind: "return", Detail: strings.Repeat("x", 30)}}})
	}
	g.FlowFunctions = PackFlow(functions)
	return g
}

func encodedGraph(t *testing.T, g *Graph) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := g.Encode(&data); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestShareStringsKeepsTheGraphAndJoinsItsNames(t *testing.T) {
	data := encodedGraph(t, compactFixture())
	g := &Graph{}
	if err := g.Decode(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	g.ShareStrings()
	if !bytes.Equal(encodedGraph(t, g), data) {
		t.Fatal("sharing strings changed the graph")
	}
	first, last := g.Calls[0].CalleeSymbolID, g.TestEdges[39].TargetSymbolID
	if unsafe.StringData(first) != unsafe.StringData(last) {
		t.Fatal("equal names do not share storage")
	}
}

func TestFlowRecordsOnDiskAreTheSame(t *testing.T) {
	g := compactFixture()
	data := encodedGraph(t, g)
	inMemory := g.FlowFunctions
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	for range 2 { // records already on disk stay where they are
		g.FlowFunctions = g.FlowFunctions.OnDisk()
		if !bytes.Equal(encodedGraph(t, g), data) {
			t.Fatal("moving the flow records to a file changed them")
		}
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("files stay behind: %v, %v", left, err)
	}
	if g.FlowFunctions.Len() != inMemory.Len() || g.FlowFunctions.Facts() != inMemory.Facts() {
		t.Fatal("moving the flow records changed their counts")
	}
	if runtime.GOOS != "windows" && g.FlowFunctions[0].data != nil {
		t.Fatal("the text is still in memory")
	}
	t.Setenv("TMPDIR", dir+"/missing")
	g.FlowFunctions = inMemory.OnDisk()
	if !bytes.Equal(encodedGraph(t, g), data) {
		t.Fatal("the records are lost without a temporary directory")
	}
}

func TestCallWordsKeepTheirSpellingAndOrder(t *testing.T) {
	for _, words := range [][]string{callResolutions[:], returnUsages[:]} {
		if !slices.IsSorted(words) {
			t.Fatalf("%q are not in order", words)
		}
	}
	call := CallEdge{Resolution: CallResolutionFuncValue, ReturnUsage: ReturnPartiallyIgnored}
	data, err := json.Marshal(call)
	if err != nil || !strings.Contains(string(data), `"resolution":"func_value","return_usage":"partially_ignored"`) {
		t.Fatalf("encoded as %s, %v", data, err)
	}
	var again CallEdge
	if err := json.Unmarshal(data, &again); err != nil || again != call {
		t.Fatalf("decoded as %+v, %v", again, err)
	}
	if data, err = json.Marshal(CallEdge{}); err != nil || strings.Contains(string(data), "resolution") || strings.Contains(string(data), "usage") {
		t.Fatalf("an empty call is encoded as %s, %v", data, err)
	}
	if err := json.Unmarshal([]byte(`{"resolution":"guess"}`), &again); err == nil {
		t.Fatal("an unknown resolution was accepted")
	}
	if got := unsafe.Sizeof(call); got > 120 {
		t.Fatalf("a call takes %d bytes, want at most 120", got)
	}
}

func TestOmittedFlowRecordsAreStillCounted(t *testing.T) {
	data := encodedGraph(t, compactFixture())
	sections, err := ScanSections(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if got := sections["calls"].Count; got != 40 {
		t.Fatalf("counted %d calls, want 40", got)
	}
	g, err := DecodeSections(bytes.NewReader(data), sections, func(name string) bool { return name != "flow_functions" }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if g.FlowFunctions.Len() != 0 || g.FlowFunctionCount() != 40 {
		t.Fatalf("%d flow functions loaded, %d counted; want 0 and 40", g.FlowFunctions.Len(), g.FlowFunctionCount())
	}
	// A wrong count only costs memory.
	section := sections["calls"]
	section.Count = 1
	sections["calls"] = section
	again, err := DecodeSections(bytes.NewReader(data), sections, func(string) bool { return true }, nil)
	if err != nil || !reflect.DeepEqual(again.Calls, g.Calls) {
		t.Fatalf("a wrong count changed the calls: %v", err)
	}
}
