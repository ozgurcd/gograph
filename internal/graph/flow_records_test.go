package graph

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func flowFixture() []FlowFunction {
	return []FlowFunction{
		{ID: "a/b/c::A", Name: "A", File: "a/b/c/c.go", Facts: []FlowFact{{Kind: "source", Arguments: [][]string{{"q"}, nil}, Line: 9}}},
		{ID: "a/b::A", Name: "A", File: "a/b/z.go", Facts: []FlowFact{{Kind: "call", Detail: `run("<x>&y")`, Line: 3}, {Kind: "return", Line: 4}}},
		{ID: "a/b::B", Name: "B", File: "a/b/a.go", Params: []FlowParameter{{Name: "x", Type: "string"}}},
		{ID: "a/b::C", Name: "C", File: "a/b/z.go"},
		{ID: "z::init", Name: "init", File: "z/1.go"},
		{ID: "z::init", Name: "init", File: "z/2.go"},
	}
}

func unpacked(t *testing.T, records FlowRecords, keep func(string) bool) []FlowFunction {
	t.Helper()
	var functions []FlowFunction
	for function, err := range records.All(keep) {
		if err != nil {
			t.Fatal(err)
		}
		functions = append(functions, function)
	}
	return functions
}

// Earlier versions wrote the functions as a list of objects. Both forms must
// decode to the same functions, and the text must not depend on their order.
func TestFlowRecordsDecodeFromBothForms(t *testing.T) {
	plain := flowFixture()
	old, err := json.Marshal(struct {
		FlowFunctions []FlowFunction `json:"flow_functions,omitempty"`
	}{plain})
	if err != nil {
		t.Fatal(err)
	}
	type held struct {
		FlowFunctions FlowRecords `json:"flow_functions,omitempty"`
	}
	encoded, err := json.Marshal(held{PackFlow(plain)})
	if err != nil {
		t.Fatal(err)
	}
	blocks := PackFlow(plain)
	slices.Reverse(blocks)
	if reversed, err := json.Marshal(held{blocks}); err != nil || !bytes.Equal(reversed, encoded) {
		t.Fatalf("encoded\n%s\nin another order\n%s, %v", encoded, reversed, err)
	}
	var decoded held
	for _, text := range [][]byte{old, encoded} {
		decoded = held{}
		if err := json.Unmarshal(text, &decoded); err != nil {
			t.Fatal(err)
		}
		if functions := unpacked(t, decoded.FlowFunctions, nil); !reflect.DeepEqual(functions, plain) {
			t.Fatalf("decoded %+v", functions)
		}
		if decoded.FlowFunctions.Len() != len(plain) || decoded.FlowFunctions.Facts() != 3 {
			t.Fatalf("counts %d and %d", decoded.FlowFunctions.Len(), decoded.FlowFunctions.Facts())
		}
	}
	for _, broken := range []string{`["a","a.go",1,1]`, `["a","a.go",1,1,"!"]`, `["a","a.go",-1,1,""]`, `["a","a.go",1,1,"",7]`, `["a",9,1,1,""]`} {
		if err := json.Unmarshal([]byte(`{"flow_functions":[`+broken+`]}`), &held{}); err == nil {
			t.Errorf("%s decoded", broken)
		}
	}
	if empty, err := json.Marshal(held{}); err != nil || string(empty) != "{}" {
		t.Fatalf("empty records encode as %s, %v", empty, err)
	}
	if err := json.Unmarshal([]byte(`{"flow_functions":[{"id":"a::A"`), &decoded); err == nil {
		t.Fatal("truncated records decoded")
	}
}

func TestFlowRecordsSelectAndJoinFiles(t *testing.T) {
	records := PackFlow(flowFixture())
	files := records.ByFile()
	if len(files) != 5 || files["a/b/z.go"].Len() != 2 {
		t.Fatalf("files: %v", files)
	}
	joined := append(slices.Clone(files["a/b/z.go"]), files["a/b/a.go"]...)
	var ids []string
	for _, function := range unpacked(t, joined, nil) {
		ids = append(ids, function.ID)
	}
	if !slices.Equal(ids, []string{"a/b::A", "a/b::B", "a/b::C"}) {
		t.Fatalf("joined files: %v", ids)
	}
	if kept := unpacked(t, records, func(file string) bool { return file == "z/2.go" }); len(kept) != 1 || kept[0].File != "z/2.go" {
		t.Fatalf("selected files: %+v", kept)
	}
}
