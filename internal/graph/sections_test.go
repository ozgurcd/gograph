package graph

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestSectionsDecodeLikeTheWholeGraph(t *testing.T) {
	g := Graph{
		Version: Version, Root: "/r",
		Files:         []FileNode{{Path: "a.go", ContentDigest: "d"}},
		Symbols:       []SymbolNode{{ID: "p::A", Name: "A", Doc: "quotes \" and <tags> \u2028 {\"calls\":["}},
		Calls:         []CallEdge{{CallerSymbolID: "p::A", CalleeRaw: "b"}},
		FlowFunctions: PackFlow([]FlowFunction{{ID: "p::A"}}),
		Build:         &BuildMetadata{Complete: true},
	}
	compact, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	indented, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"compact": compact, "indented": indented} {
		sections, err := ScanSections(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var whole Graph
		if err := whole.Decode(bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		all, err := DecodeSections(bytes.NewReader(data), sections, func(string) bool { return true }, nil)
		if err != nil || !reflect.DeepEqual(*all, whole) {
			t.Errorf("%s: all sections = %+v (%v), want %+v", name, all, err, whole)
		}
		some, err := DecodeSections(bytes.NewReader(data), sections, func(member string) bool { return member != "calls" }, nil)
		whole.Calls = nil
		if err != nil || !reflect.DeepEqual(*some, whole) {
			t.Errorf("%s: without calls = %+v (%v), want %+v", name, some, err, whole)
		}
	}
}

func TestSectionsPassCallsOnWithoutKeepingThem(t *testing.T) {
	want := []CallEdge{
		{CallerSymbolID: "a::F", CallerName: "F", CalleeRaw: "g", CalleeSymbolID: "a::g", File: "a.go", Line: 3},
		{CallerSymbolID: "a::F", CallerName: "F", CalleeRaw: "h", File: "a.go", Line: 4, Precise: true},
	}
	for name, g := range map[string]Graph{"calls": {Calls: want}, "null": {}, "empty": {Calls: []CallEdge{}}} {
		data, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		sections, err := ScanSections(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		var got []CallEdge
		read, err := DecodeSections(bytes.NewReader(data), sections, func(string) bool { return true }, func(call *CallEdge) { got = append(got, *call) })
		if err != nil || len(read.Calls) != 0 || len(got) != len(g.Calls) || len(got) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%s: read %+v and kept %+v (%v)", name, got, read.Calls, err)
		}
	}
	data := []byte(`{"calls":[{"line":"three"}]}`)
	sections, err := ScanSections(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeSections(bytes.NewReader(data), sections, func(string) bool { return true }, func(*CallEdge) {}); err == nil {
		t.Error("an invalid call must be an error")
	}
}

func TestSectionsRejectUnusableRanges(t *testing.T) {
	data := []byte(`{"version":"2","files":[{"path":"a.go"}]}`)
	all := func(string) bool { return true }
	for name, sections := range map[string]map[string]Section{
		"negative":   {"files": {Offset: -1, Length: 4}},
		"empty":      {"files": {Offset: 5, Length: 0}},
		"misaligned": {"files": {Offset: 22, Length: 5}},
		"wrong type": {"files": {Offset: 11, Length: 3}},
		"past end":   {"files": {Offset: 4000, Length: 10}},
	} {
		if g, err := DecodeSections(bytes.NewReader(data), sections, all, nil); err == nil {
			t.Errorf("%s range decoded as %+v", name, g)
		}
	}
	for _, broken := range []string{"", "[]", `{"version":"2"`, `{"version":}`} {
		if sections, err := ScanSections(bytes.NewReader([]byte(broken))); err == nil {
			t.Errorf("ScanSections(%q) = %v", broken, sections)
		}
	}
}
