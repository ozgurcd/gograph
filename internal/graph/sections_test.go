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
		all, err := DecodeSections(bytes.NewReader(data), sections, func(string) bool { return true })
		if err != nil || !reflect.DeepEqual(*all, whole) {
			t.Errorf("%s: all sections = %+v (%v), want %+v", name, all, err, whole)
		}
		some, err := DecodeSections(bytes.NewReader(data), sections, func(member string) bool { return member != "calls" })
		whole.Calls = nil
		if err != nil || !reflect.DeepEqual(*some, whole) {
			t.Errorf("%s: without calls = %+v (%v), want %+v", name, some, err, whole)
		}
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
		if g, err := DecodeSections(bytes.NewReader(data), sections, all); err == nil {
			t.Errorf("%s range decoded as %+v", name, g)
		}
	}
	for _, broken := range []string{"", "[]", `{"version":"2"`, `{"version":}`} {
		if sections, err := ScanSections(bytes.NewReader([]byte(broken))); err == nil {
			t.Errorf("ScanSections(%q) = %v", broken, sections)
		}
	}
}
