package search_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
)

// flowSourcesGraph has count request handlers. Each passes its value to a sink
// of its own and into a lattice that all of them share, with a sink at its end.
func flowSourcesGraph(root string, count, levels int) *graph.Graph {
	g := flowLatticeGraph(root, levels)
	for number := range count {
		name, file := fmt.Sprintf("Handle%d", number), fmt.Sprintf("handle%d.go", number)
		g.FlowFunctions = append(g.FlowFunctions, graph.PackFlow([]graph.FlowFunction{{
			ID: "example.com/app::" + name, Name: name, File: file,
			Facts: []graph.FlowFact{
				{Kind: "source", Target: "body", SourceKind: "http_request", Detail: "body", Line: 1},
				{Kind: "call", Target: "$call:2:1", Inputs: []string{"body"}, Arguments: [][]string{{"body"}}, Callee: "f0_0", Detail: "f0_0(body)", Line: 2, Column: 1},
				{Kind: "sink", Inputs: []string{"body.name"}, Callee: "os.ReadFile", SinkKind: "filesystem", Detail: "os.ReadFile(body.name)", Line: 3},
			},
		}})...)
		g.Calls = append(g.Calls, graph.CallEdge{CallerSymbolID: "example.com/app::" + name, CalleeRaw: "f0_0", CalleeSymbolID: "example.com/app::f0_0", File: file, Line: 2})
	}
	return g
}

// An exhausted budget must not have gone to the first sources alone.
func TestFlowSharesTheBudgetBetweenSources(t *testing.T) {
	const sources = 20
	g := flowSourcesGraph(t.TempDir(), sources, 12)
	report, err := search.FlowWithReport(g, search.FlowOptions{MaxWork: 40 * sources})
	if err != nil {
		t.Fatal(err)
	}
	if report.Completeness.Complete || report.Completeness.Work > report.Completeness.MaxWork {
		t.Fatalf("completeness = %+v", report.Completeness)
	}
	reached := map[string]bool{}
	for _, result := range report.Results {
		if result.Sink.Kind == "filesystem" {
			reached[result.Source.Function] = true
		}
	}
	if len(reached) != sources {
		t.Fatalf("the nearest sink of %d of %d sources was found", len(reached), sources)
	}
}

// Sharing must not make an analysis incomplete whose work fits the budget,
// however unevenly the sources need it.
func TestFlowCompletesWithExactlyTheWorkItNeeds(t *testing.T) {
	g := flowSourcesGraph(t.TempDir(), 3, 10)
	for number := range 50 {
		name := fmt.Sprintf("Small%d", number)
		g.FlowFunctions = append(g.FlowFunctions, graph.PackFlow([]graph.FlowFunction{{
			ID: "example.com/app::" + name, Name: name, File: name + ".go",
			Facts: []graph.FlowFact{
				{Kind: "source", Target: "body", SourceKind: "http_request", Detail: "body", Line: 1},
				{Kind: "sink", Inputs: []string{"body"}, Callee: "os.ReadFile", SinkKind: "filesystem", Detail: "os.ReadFile(body)", Line: 2},
			},
		}})...)
	}
	full, err := search.FlowWithReport(g, search.FlowOptions{})
	if err != nil || !full.Completeness.Complete {
		t.Fatalf("%+v, %v", full.Completeness, err)
	}
	exact, err := search.FlowWithReport(g, search.FlowOptions{MaxWork: full.Completeness.Work})
	if err != nil || !exact.Completeness.Complete || exact.Completeness.Work != full.Completeness.Work {
		t.Fatalf("with a budget of %d: %+v, %v", full.Completeness.Work, exact.Completeness, err)
	}
	if want, got := encoded(t, full.Results), encoded(t, exact.Results); want != got {
		t.Fatalf("findings differ:\n%s\n%s", want, got)
	}
	less, err := search.FlowWithReport(g, search.FlowOptions{MaxWork: full.Completeness.Work - 1})
	if err != nil || less.Completeness.Complete {
		t.Fatalf("with one step less: %+v, %v", less.Completeness, err)
	}
}

// Values that cannot reach a sink are not followed.
func TestFlowSpendsNoWorkOnValuesWithoutASink(t *testing.T) {
	g := &graph.Graph{Root: t.TempDir(), FlowFunctions: graph.PackFlow([]graph.FlowFunction{{
		ID: "example.com/app::Handle", Name: "Handle", File: "handle.go",
		Facts: []graph.FlowFact{
			{Kind: "source", Target: "body", SourceKind: "http_request", Detail: "body", Line: 1},
			{Kind: "transfer", Target: "copy", Inputs: []string{"body"}, Detail: "copy := body", Line: 2},
			{Kind: "sink", Inputs: []string{"constant"}, Callee: "os.ReadFile", SinkKind: "filesystem", Detail: "os.ReadFile(constant)", Line: 3},
		},
	}})}
	report, err := search.FlowWithReport(g, search.FlowOptions{})
	if err != nil || !report.Completeness.Complete || report.Completeness.Work != 0 || len(report.Results) != 0 {
		t.Fatalf("%+v, %v", report, err)
	}
}

// The command reads the calls while it loads the index and keeps no edges.
func TestFlowReadsCallsFromTheGraphOrTheOptions(t *testing.T) {
	want, err := search.FlowWithReport(flowSourcesGraph(t.TempDir(), 4, 5), search.FlowOptions{})
	if err != nil || len(want.Results) == 0 {
		t.Fatalf("%+v, %v", want, err)
	}
	g := flowSourcesGraph(t.TempDir(), 4, 5)
	options := search.FlowOptions{}
	options.Calls = search.NewFlowCalls(options)
	for index := range g.Calls {
		options.Calls.Add(&g.Calls[index])
	}
	g.Calls = nil
	got, err := search.FlowWithReport(g, options)
	if err != nil {
		t.Fatal(err)
	}
	if encoded(t, want.Results) != encoded(t, got.Results) {
		t.Fatalf("got %s\nwant %s", encoded(t, got.Results), encoded(t, want.Results))
	}
}

func encoded(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
