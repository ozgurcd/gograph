package graph

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// filled sets every encoded field of a record, so that a field without a
// column in its table is lost and noticed.
func filled[T any](t *testing.T, number int) T {
	t.Helper()
	var record T
	value := reflect.ValueOf(&record).Elem()
	for i := range value.NumField() {
		if value.Type().Field(i).Tag.Get("json") == "-" {
			continue
		}
		switch field := value.Field(i); field.Kind() {
		case reflect.String:
			field.SetString(fmt.Sprintf("%s <%d>", value.Type().Field(i).Name, number%3))
		case reflect.Int:
			field.SetInt(int64(100*i + number))
		case reflect.Uint8:
			field.SetUint(uint64(1 + number%4))
		case reflect.Bool:
			field.SetBool(true)
		default:
			t.Fatalf("%s has a kind without a test value", value.Type().Field(i).Name)
		}
	}
	return record
}

func tableFixture(t *testing.T) Graph {
	g := Graph{Version: Version, Root: "/r"}
	for number := range 7 {
		g.Calls = append(g.Calls, filled[CallEdge](t, number))
		g.TestEdges = append(g.TestEdges, filled[TestEdge](t, number))
		g.FieldUses = append(g.FieldUses, filled[FieldUse](t, number))
		g.VariableUses = append(g.VariableUses, filled[VariableUse](t, number))
	}
	g.Calls = append(g.Calls, CallEdge{}, CallEdge{Line: 3}, CallEdge{Synthetic: true}, CallEdge{FunctionValue: true}, CallEdge{QualifierType: "last"})
	g.TestEdges = append(g.TestEdges, TestEdge{}, TestEdge{QualifierType: "last"})
	return g
}

func TestTablesKeepEveryField(t *testing.T) {
	g := tableFixture(t)
	data, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range []string{"calls", "test_edges", "field_uses", "variable_uses"} {
		if !bytes.Contains(data, []byte(`"`+section+`":[[`)) {
			t.Errorf("%s are not a table", section)
		}
	}
	for name, decode := range map[string]func(*Graph) error{
		"json":   func(got *Graph) error { return json.Unmarshal(data, got) },
		"stream": func(got *Graph) error { return got.Decode(bytes.NewReader(data)) },
	} {
		var got Graph
		if err := decode(&got); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, g) {
			t.Errorf("%s: decoded %+v\nwant %+v", name, got, g)
		}
	}
}

func TestIndexesOfEarlierVersionsStayReadable(t *testing.T) {
	g := tableFixture(t)
	old, err := json.Marshal(plainGraph(g)) // lists of objects
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(old, []byte(`"calls":[{"caller_symbol_id":`)) {
		t.Fatalf("not the form of earlier versions: %.200s", old)
	}
	var got Graph
	if err := got.Decode(bytes.NewReader(old)); err != nil || !reflect.DeepEqual(got, g) {
		t.Fatalf("decoded %+v, %v", got, err)
	}
}

func TestTablesTellMissingFromEmpty(t *testing.T) {
	for _, g := range []Graph{{}, {Calls: []CallEdge{}}} {
		data, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		var got Graph
		if err := json.Unmarshal(data, &got); err != nil || (got.Calls == nil) != (g.Calls == nil) {
			t.Errorf("%s decoded to %#v, %v", data, got.Calls, err)
		}
	}
}

func TestTablesRejectDamagedRows(t *testing.T) {
	for _, row := range []string{
		`["a",2]`, `["a",-1]`, `[1]`, `["a","b","f","line"]`, `["a","b","f",1.5]`, `[true]`, `["a","b","f",1,2,"c","d","unheard_of"]`, `["a","b","f",99999999999999999999]`, `[["a"]]`,
	} {
		var g Graph
		if err := json.Unmarshal([]byte(`{"calls":[`+row+`]}`), &g); err == nil {
			t.Errorf("%s decoded to %+v", row, g.Calls)
		}
	}
	// A later version may append columns.
	var g Graph
	row := `["a","b","f",1,2,"c","d","resolved_static",2,"assigned","T","new",{"x":[1]}]`
	if err := json.Unmarshal([]byte(`{"calls":[`+row+`,["a"]]}`), &g); err != nil || len(g.Calls) != 2 || g.Calls[0].QualifierType != "T" || !g.Calls[0].Precise {
		t.Fatalf("decoded %+v, %v", g.Calls, err)
	}
}

// Real calls repeat their names: that is what the tables save.
func TestTablesAreSmall(t *testing.T) {
	var g Graph
	for number := range 1000 {
		g.Calls = append(g.Calls, CallEdge{
			CallerSymbolID: fmt.Sprintf("example.com/project/internal/service::(*Server).Handle%d", number/20), CallerName: fmt.Sprintf("(*Server).Handle%d", number/20),
			CalleeRaw: fmt.Sprintf("s.store.Read%d", number%50), CalleeSymbolID: fmt.Sprintf("example.com/project/internal/store::(*Store).Read%d", number%50),
			File: "internal/service/server.go", Line: number, Column: 9, Precise: true, Resolution: CallResolutionStatic, ReturnUsage: ReturnAssigned,
		})
	}
	var data strings.Builder
	if err := g.Encode(&data); err != nil {
		t.Fatal(err)
	}
	if size := data.Len() / len(g.Calls); size > 50 {
		t.Fatalf("a call takes %d bytes in the index", size)
	}
}
