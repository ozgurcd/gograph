package graph

import (
	"bytes"
	"fmt"
	"reflect"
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

func TestDetachedFlowComesBackUnchanged(t *testing.T) {
	g := compactFixture()
	data := encodedGraph(t, g)
	var stored bytes.Buffer
	detached, err := g.FlowFunctions.Detach(&stored)
	if err != nil {
		t.Fatal(err)
	}
	g.FlowFunctions = detached.Attach(&stored)
	if !bytes.Equal(encodedGraph(t, g), data) {
		t.Fatal("detaching changed the flow records")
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
	g, err := DecodeSections(bytes.NewReader(data), sections, func(name string) bool { return name != "flow_functions" })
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
	again, err := DecodeSections(bytes.NewReader(data), sections, func(string) bool { return true })
	if err != nil || !reflect.DeepEqual(again.Calls, g.Calls) {
		t.Fatalf("a wrong count changed the calls: %v", err)
	}
}
