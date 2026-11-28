package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/search"
	"github.com/ozgurcd/gograph/internal/testmemory"
)

// testMemoryRequest holds the tests flags that read or write test memory.
type testMemoryRequest struct {
	skipPassed bool
	run        bool   // run the selection and record its results
	record     string // go test -json file, or "-" for stdin
	goFlags    string
	inputs     []string
	trustEnv   bool
	graph      *graph.Graph // the graph the selection was made from

	opened bool
	memory *testmemory.Memory
	reason string
}

// testMemory is set while a tests selection should leave out tests that
// already passed on identical inputs, or be run and recorded.
var testMemory *testMemoryRequest

// maxCombinedRunBytes bounds the single -run pattern of a combined --run
// invocation; longer selections run one go test per package.
const maxCombinedRunBytes = 4096

// parse consumes one test-memory flag at args[*index], if it is one.
func (r *testMemoryRequest) parse(args []string, index *int) (bool, error) {
	value := func(name string) (string, error) {
		if *index+1 >= len(args) {
			return "", fmt.Errorf("%s requires a value", name)
		}
		*index++
		return args[*index], nil
	}
	argument := args[*index]
	name, inline, hasInline := strings.Cut(argument, "=")
	switch name {
	case "--skip-passed", "--trust-env", "--run":
		if hasInline {
			return true, fmt.Errorf("%s takes no value", name)
		}
		switch name {
		case "--trust-env":
			r.trustEnv = true
		case "--run":
			r.run = true
		default:
			r.skipPassed = true
		}
	case "--record", "--go-flags", "--input":
		v := inline
		if !hasInline {
			var err error
			if v, err = value(name); err != nil {
				return true, err
			}
		}
		switch name {
		case "--record":
			if v == "" {
				return true, fmt.Errorf("--record requires a go test -json file or -")
			}
			r.record = v
		case "--go-flags":
			r.goFlags = v
		case "--input":
			if strings.TrimSpace(v) == "" {
				return true, fmt.Errorf("--input requires a repository-relative path")
			}
			r.inputs = append(r.inputs, v)
		}
	default:
		return false, nil
	}
	return true, nil
}

// open opens test memory for a current graph once per command, or explains
// why it cannot be used; then nothing is skipped or recorded.
func (r *testMemoryRequest) open(g *graph.Graph) (*testmemory.Memory, string) {
	if r.opened {
		return r.memory, r.reason
	}
	r.opened = true
	r.memory, r.reason = openTestMemory(g, *r)
	return r.memory, r.reason
}

func openTestMemory(g *graph.Graph, request testMemoryRequest) (*testmemory.Memory, string) {
	if stale := loadedGraphStale(g); stale.IsStale {
		return nil, "the graph is stale, so the import closure of each test may be out of date; run gograph build . first"
	}
	memory, ok, err := testmemory.Open(graphRoot(g), g, testmemory.Options{
		GoFlags: request.goFlags, Inputs: request.inputs, TrustEnv: request.trustEnv,
		BuildTags: append([]string(nil), queryBuildTags...),
	})
	if !ok {
		return nil, testmemory.DirEnv + "=off disables test memory"
	}
	if err != nil {
		return nil, err.Error()
	}
	return memory, ""
}

// skipPassedTests removes tests that already passed on identical inputs from
// selection and reports them on stderr (text) or in previously_passed (JSON).
func skipPassedTests(selection *search.TestSelection, request *testMemoryRequest) int {
	g := request.graph
	if g == nil {
		return 0
	}
	memory, reason := request.open(g)
	if memory == nil {
		fmt.Fprintf(os.Stderr, "gograph tests: test memory unavailable (%s); no test is skipped\n", reason)
		return 0
	}
	keys := map[string]string{}
	without := 0
	selection.SkipPassed(func(importPath, dir, name string) bool {
		key, ok := keys[importPath]
		if !ok {
			var err error
			if key, err = memory.Key(importPath, dir); err != nil {
				without++
				fmt.Fprintf(os.Stderr, "gograph tests: test memory unavailable for %s (%v); its tests run\n", importPath, err)
			}
			keys[importPath] = key
		}
		return key != "" && memory.Passed(key, name)
	})
	if !jsonMode {
		if len(selection.PreviouslyPassed) > 0 {
			names := make([]string, 0, len(selection.PreviouslyPassed))
			for _, test := range selection.PreviouslyPassed {
				names = append(names, test.Package+"."+test.Name)
			}
			fmt.Fprintf(os.Stderr, "gograph tests: skipped %d test(s) that already passed on identical inputs: %s\n", len(names), strings.Join(names, " "))
		}
		fmt.Fprintf(os.Stderr, "gograph tests: test memory: %d skipped, %d to run, %d package(s) without memory\n", len(selection.PreviouslyPassed), selection.TestCount, without)
	}
	return 0
}

// goTestEvent is one line of go test -json output.
type goTestEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

type testOutcome struct {
	passed, failed []string
	// packageFailed: the package's run failed. With no failing test (TestMain
	// exit status, a post-run leak check) the passes are not trusted.
	packageFailed bool
}

// forbiddenGoFlags select which tests or subtests run, or how go test runs
// them, which gograph controls; recording such a run would claim passes for
// tests that did not fully run.
var forbiddenGoFlags = []string{"run", "skip", "list", "bench", "fuzz", "json", "tags", "c", "o"}

// validateGoFlags refuses go test flags that would make recorded results claim
// more than ran.
func validateGoFlags(goFlags string) error {
	for _, field := range strings.Fields(goFlags) {
		if !strings.HasPrefix(field, "-") {
			continue
		}
		name := strings.TrimLeft(field, "-")
		name, _, _ = strings.Cut(name, "=")
		name = strings.TrimPrefix(name, "test.")
		for _, forbidden := range forbiddenGoFlags {
			if name == forbidden {
				return fmt.Errorf("--go-flags may not contain -%s: gograph selects the tests, -tags and -json itself (use --tags for build tags)", forbidden)
			}
		}
	}
	return nil
}

// collectTestOutcomes reads go test -json output and returns each package's
// top-level tests that passed and failed. echo, when set, receives the test
// output text as go test would print it.
func collectTestOutcomes(input io.Reader, echo io.Writer) (map[string]*testOutcome, error) {
	outcomes := map[string]*testOutcome{}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			if echo != nil && line != "" {
				_, _ = fmt.Fprintln(echo, line)
			}
			continue
		}
		var event goTestEvent
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		if echo != nil && event.Action == "output" {
			_, _ = io.WriteString(echo, event.Output)
		}
		if event.Action != "pass" && event.Action != "fail" {
			continue
		}
		o := outcomes[event.Package]
		if o == nil {
			o = &testOutcome{}
			outcomes[event.Package] = o
		}
		if event.Test == "" {
			o.packageFailed = o.packageFailed || event.Action == "fail"
			continue
		}
		if strings.Contains(event.Test, "/") {
			continue
		}
		if event.Action == "pass" {
			o.passed = append(o.passed, event.Test)
		} else {
			o.failed = append(o.failed, event.Test)
		}
	}
	return outcomes, scanner.Err()
}

// recordTestOutcomes stores outcomes under each package's input key and
// prints a summary; packages without a usable key are named on stderr.
func recordTestOutcomes(memory *testmemory.Memory, outcomes map[string]*testOutcome) error {
	packages := make([]string, 0, len(outcomes))
	for importPath := range outcomes {
		packages = append(packages, importPath)
	}
	sort.Strings(packages)
	passed, failed, recorded := 0, 0, 0
	var skipped []string
	for _, importPath := range packages {
		dir, ok := memory.PackageDir(importPath)
		if !ok {
			skipped = append(skipped, importPath+" (not in the graph)")
			continue
		}
		key, err := memory.Key(importPath, dir)
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s (%v)", importPath, err))
			continue
		}
		o := outcomes[importPath]
		if o.packageFailed && len(o.failed) == 0 && len(o.passed) > 0 {
			// The package failed without a failing test, so something after
			// or around the tests (TestMain, a leak check) failed.
			skipped = append(skipped, importPath+" (the package failed without a failing test, so its passes are not recorded)")
			o.passed = nil
		}
		if len(o.passed) == 0 && len(o.failed) == 0 {
			continue
		}
		if err := memory.Update(key, importPath, o.passed, o.failed); err != nil {
			return fmt.Errorf("record %s: %w", importPath, err)
		}
		passed += len(o.passed)
		failed += len(o.failed)
		recorded++
	}
	fmt.Printf("recorded %d passed and forgot %d failed test(s) in %d package(s) (%s)\n", passed, failed, recorded, memory.GoVersion())
	for _, s := range skipped {
		fmt.Fprintf(os.Stderr, "not recorded: %s\n", s)
	}
	return nil
}

// runTestRecord reads go test -json output and records each top-level test
// that passed, and forgets each that failed, under its package's input key.
func runTestRecord(g *graph.Graph, request testMemoryRequest) int {
	memory, reason := openTestMemory(g, request)
	if memory == nil {
		return failCommandf("tests", "test memory unavailable: %s", reason)
	}
	var input io.Reader = os.Stdin
	if request.record != "-" {
		file, err := os.Open(request.record)
		if err != nil {
			return failCommandf("tests", "open go test -json output: %v", err)
		}
		defer func() { _ = file.Close() }()
		input = file
	}
	outcomes, err := collectTestOutcomes(input, nil)
	if err != nil {
		return failCommandf("tests", "read go test -json output: %v", err)
	}
	if err := recordTestOutcomes(memory, outcomes); err != nil {
		return failCommandf("tests", "%v", err)
	}
	return 0
}

// runSelectedTests runs the selection's tests (never benchmarks) with the
// selection's -tags, --go-flags and -json, prints their output, records the
// results in test memory, and fails when go test fails. All packages share one
// go test invocation, so go runs them in parallel, with one -run pattern of
// the selected names (a test of the same name in another selected package
// also runs and is recorded); a pattern over the bound runs per package.
func runSelectedTests(selection search.TestSelection, request *testMemoryRequest) int {
	g := request.graph
	var packages []string
	names := map[string]bool{}
	runAll := false
	for _, pkg := range selection.Packages {
		runnable := false
		for _, test := range pkg.Tests {
			if !strings.HasPrefix(test.Name, "Benchmark") {
				names[test.Name] = true
				runnable = true
			}
		}
		if runnable {
			packages = append(packages, pkg.ImportPath)
			runAll = runAll || pkg.RunAll
		}
	}
	if len(packages) == 0 {
		fmt.Fprintln(os.Stderr, "gograph tests: no test to run")
		return 0
	}
	base := []string{"test"}
	if len(selection.BuildTags) > 0 {
		base = append(base, "-tags="+strings.Join(selection.BuildTags, ","))
	}
	base = append(base, strings.Fields(request.goFlags)...)
	base = append(base, "-json")

	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	combined := "^(" + strings.Join(sorted, "|") + ")$"
	var invocations [][]string
	switch {
	case runAll && len(selection.Packages) == 1:
		invocations = [][]string{append(append([]string(nil), base...), packages...)}
	case len(combined) <= maxCombinedRunBytes:
		invocations = [][]string{append(append(append([]string(nil), base...), packages...), "-run", combined)}
	default:
		for _, pkg := range selection.Packages {
			for _, pattern := range pkg.RunPatterns {
				invocations = append(invocations, append(append([]string(nil), base...), pkg.ImportPath, "-run", pattern))
			}
			if pkg.RunAll {
				invocations = append(invocations, append(append([]string(nil), base...), pkg.ImportPath))
			}
		}
	}

	all := map[string]*testOutcome{}
	failedRun := false
	for _, args := range invocations {
		fmt.Fprintf(os.Stderr, "gograph tests: go %s\n", strings.Join(args, " "))
		cmd := exec.Command("go", args...)
		cmd.Dir = graphRoot(g)
		cmd.Stderr = os.Stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return failCommandf("tests", "run go test: %v", err)
		}
		if err := cmd.Start(); err != nil {
			return failCommandf("tests", "run go test: %v", err)
		}
		outcomes, readErr := collectTestOutcomes(stdout, os.Stdout)
		if err := cmd.Wait(); err != nil {
			failedRun = true
		}
		if readErr != nil {
			return failCommandf("tests", "read go test output: %v", readErr)
		}
		for importPath, o := range outcomes {
			if all[importPath] == nil {
				all[importPath] = &testOutcome{}
			}
			all[importPath].passed = append(all[importPath].passed, o.passed...)
			all[importPath].failed = append(all[importPath].failed, o.failed...)
		}
	}
	if memory, reason := request.open(g); memory == nil {
		fmt.Fprintf(os.Stderr, "gograph tests: test memory unavailable (%s); results are not recorded\n", reason)
	} else if err := recordTestOutcomes(memory, all); err != nil {
		fmt.Fprintf(os.Stderr, "gograph tests: %v\n", err)
	}
	if failedRun {
		return failCommand("tests", "go test failed")
	}
	return 0
}
