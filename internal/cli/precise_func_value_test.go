package cli

import (
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
)

// TestPreciseFuncFieldCallsAreNotMethodCallers checks that calls through
// func-typed fields (d.start()) are labelled function-value calls on a
// precise graph and never make callers of a same-named method, whatever the
// receiver expression; and that a static call inside a method nothing calls
// is still resolved.
func TestPreciseFuncFieldCallsAreNotMethodCallers(t *testing.T) {
	setDeterministicBuildEnvironment(t, "")
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/funcvalue\n\ngo 1.22\n",
		"app/app.go": `package app

import "time"

type jobLauncher struct{}

func (l *jobLauncher) start() error { return nil }

type runtime struct {
	start func() error
	Now   func() time.Time
}

func startWeb() error { return nil }

func newRuntime() runtime { return runtime{start: startWeb, Now: time.Now} }

type manager struct{ launcher *jobLauncher }

// run is never called, so CHA has no node for it.
func (m *manager) run() error { return m.launcher.start() }

func viaCallResult() error {
	d := newRuntime()
	return d.start()
}

func viaRange(rts []runtime) {
	for _, d := range rts {
		_ = d.start()
	}
}

type embeds struct{ runtime }

func viaEmbed(e embeds) error { return e.start() }

func viaNow(d runtime) time.Time { return d.Now() }
`,
	}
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
	byCaller := map[string]graph.CallEdge{}
	for _, call := range g.Calls {
		if strings.Contains(call.CalleeRaw, ".") && !call.Synthetic {
			byCaller[call.CallerName+" "+call.CalleeRaw] = call
		}
	}
	for _, key := range []string{"viaCallResult d.start", "viaRange d.start", "viaEmbed e.start", "viaNow d.Now"} {
		call, ok := byCaller[key]
		if !ok || call.Resolution != graph.CallResolutionFuncValue || call.CalleeSymbolID != "" {
			t.Fatalf("%s is a function-value call: %+v (present=%v)", key, call, ok)
		}
	}
	run := byCaller["(*manager).run m.launcher.start"]
	if run.CalleeSymbolID != "example.com/funcvalue/app::(*jobLauncher).start" || run.Resolution != graph.CallResolutionStatic {
		t.Fatalf("a static call in an uncalled method is resolved: %+v", run)
	}
	callers := search.Callers(g, "jobLauncher.start", true, true)
	if len(callers) != 1 || !strings.Contains(callers[0].Name, "run") {
		t.Fatalf("only the real caller remains: %+v", callers)
	}
	if now := search.Callers(g, "time::Now", true, true); len(now) != 0 {
		for _, caller := range now {
			if strings.Contains(caller.Name, "viaNow") {
				t.Fatalf("a func field named Now is not a call of time.Now: %+v", now)
			}
		}
	}
}
