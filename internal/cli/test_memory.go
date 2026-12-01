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
	"sync"
	"time"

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
	maxTime    time.Duration // --run: stop go test after this long (0: no limit)
	stopOnFail bool          // --run: stop go test after the first failing package
	graph      *graph.Graph  // the graph the selection was made from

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
	case "--skip-passed", "--trust-env", "--run", "--stop-on-fail":
		if hasInline {
			return true, fmt.Errorf("%s takes no value", name)
		}
		switch name {
		case "--trust-env":
			r.trustEnv = true
		case "--run":
			r.run = true
		case "--stop-on-fail":
			r.stopOnFail = true
		default:
			r.skipPassed = true
		}
	case "--record", "--go-flags", "--input", "--max-time":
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
		case "--max-time":
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return true, fmt.Errorf("--max-time requires a positive duration such as 10m or 1h30m")
			}
			r.maxTime = d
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

// maxShownReasons bounds the calls named per package when test memory is
// refused; the count is always printed.
const maxShownReasons = 5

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
	total := len(selection.Packages)
	keys := map[string]*testmemory.Package{}
	without, unremembered := 0, 0
	for _, pkg := range selection.Packages {
		p, err := memory.Package(pkg.ImportPath, pkg.Dir)
		if err != nil {
			without++
			fmt.Fprintf(os.Stderr, "gograph tests: test memory unavailable for %s (%v); its tests run\n", pkg.ImportPath, err)
			continue
		}
		keys[pkg.ImportPath] = p
		names := make([]string, 0, len(pkg.Tests))
		for _, test := range pkg.Tests {
			names = append(names, test.Name)
		}
		if len(p.Reasons) == 0 {
			continue
		}
		remembered := p.Remembered(names)
		unremembered += len(names) - remembered
		switch {
		case p.Blocked != "":
			without++
			fmt.Fprintf(os.Stderr, "gograph tests: test memory unavailable for %s (%s; %s); its tests run (--trust-env accepts them)\n", pkg.ImportPath, p.Blocked, p.Explain(maxShownReasons))
		case remembered < len(names):
			fmt.Fprintf(os.Stderr, "gograph tests: %d of %d selected test(s) in %s reach %s; those run every time (--trust-env accepts them)\n", len(names)-remembered, len(names), pkg.ImportPath, p.Explain(maxShownReasons))
		}
	}
	selection.SkipPassed(func(importPath, dir, name string) bool {
		p := keys[importPath]
		return p != nil && p.Remembers(name) && memory.Passed(p.Key, name)
	})
	if !jsonMode {
		if len(selection.PreviouslyPassed) > 0 {
			names := make([]string, 0, len(selection.PreviouslyPassed))
			for _, test := range selection.PreviouslyPassed {
				names = append(names, test.Package+"."+test.Name)
			}
			fmt.Fprintf(os.Stderr, "gograph tests: skipped %d test(s) that already passed on identical inputs: %s\n", len(names), strings.Join(names, " "))
		}
		fmt.Fprintf(os.Stderr, "gograph tests: test memory: %d skipped, %d to run, %d of %d package(s) without memory, %d test(s) not remembered because they reach inputs the key cannot see\n", len(selection.PreviouslyPassed), selection.TestCount, without, total, unremembered)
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

// goFlagAlternative names what to use instead of a refused go test flag.
func goFlagAlternative(flag string) string {
	switch flag {
	case "run", "skip":
		return "to run chosen tests, name them as the selector (gograph tests <TestName> --run), or print the go test lines with --format go-test and edit them"
	case "tags":
		return "use --tags for build tags"
	case "bench", "fuzz", "list":
		return "run go test -" + flag + " directly; test memory records only plain test runs"
	default:
		return "gograph sets output flags itself; run go test directly for -" + flag
	}
}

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
				return fmt.Errorf("--go-flags may not contain -%s: gograph selects the tests, -tags and -json itself; %s", forbidden, goFlagAlternative(forbidden))
			}
		}
	}
	return nil
}

// collectTestOutcomes reads go test -json output and returns each package's
// top-level tests that passed and failed. echo, when set, receives the test
// output text as go test would print it; done, when set, receives each package
// as soon as go test reports its result.
func collectTestOutcomes(input io.Reader, echo io.Writer, done func(string, *testOutcome)) (map[string]*testOutcome, error) {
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
		// go test -json reports compiler and cgo diagnostics as build-output
		// events, not on stderr; echo them so a build failure names its cause.
		if echo != nil && (event.Action == "output" || event.Action == "build-output") {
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
			if done != nil {
				done(event.Package, o)
			}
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

// testRecorder stores outcomes under each package's input key as packages
// finish and prints one summary at the end; packages without a usable key are
// named on stderr.
type testRecorder struct {
	memory                   *testmemory.Memory
	passed, failed, recorded int
	unremembered             int
	skipped                  []string
}

// record stores one finished package's outcome.
func (r *testRecorder) record(importPath string, o *testOutcome) error {
	dir, ok := r.memory.PackageDir(importPath)
	if !ok {
		r.skipped = append(r.skipped, importPath+" (not in the graph)")
		return nil
	}
	p, err := r.memory.Package(importPath, dir)
	if err != nil {
		r.skipped = append(r.skipped, fmt.Sprintf("%s (%v)", importPath, err))
		return nil
	}
	passed := o.passed
	if o.packageFailed && len(o.failed) == 0 && len(passed) > 0 {
		// The package failed without a failing test, so something after
		// or around the tests (TestMain, a leak check) failed.
		r.skipped = append(r.skipped, importPath+" (the package failed without a failing test, so its passes are not recorded)")
		passed = nil
	}
	if p.Blocked != "" && len(p.Reasons) > 0 {
		r.unremembered += len(passed)
		r.skipped = append(r.skipped, fmt.Sprintf("%s (%s; %s; --trust-env accepts them)", importPath, p.Blocked, p.Explain(maxShownReasons)))
		return nil
	}
	if len(p.Reasons) > 0 {
		kept := passed[:0:0]
		for _, test := range passed {
			if p.Remembers(test) {
				kept = append(kept, test)
			}
		}
		if dropped := len(passed) - len(kept); dropped > 0 {
			r.unremembered += dropped
			r.skipped = append(r.skipped, fmt.Sprintf("%s: %d passed test(s) reach %s (--trust-env accepts them)", importPath, dropped, p.Explain(maxShownReasons)))
		}
		passed = kept
	}
	if len(passed) == 0 && len(o.failed) == 0 {
		return nil
	}
	if err := r.memory.Update(p.Key, importPath, passed, o.failed); err != nil {
		return fmt.Errorf("record %s: %w", importPath, err)
	}
	r.passed += len(passed)
	r.failed += len(o.failed)
	r.recorded++
	return nil
}

func (r *testRecorder) summary() {
	fmt.Printf("recorded %d passed and forgot %d failed test(s) in %d package(s) (%s)\n", r.passed, r.failed, r.recorded, r.memory.GoVersion())
	for _, s := range r.skipped {
		fmt.Fprintf(os.Stderr, "not recorded: %s\n", s)
	}
}

// recordTestOutcomes stores outcomes under each package's input key and
// prints a summary.
func recordTestOutcomes(memory *testmemory.Memory, outcomes map[string]*testOutcome) error {
	packages := make([]string, 0, len(outcomes))
	for importPath := range outcomes {
		packages = append(packages, importPath)
	}
	sort.Strings(packages)
	r := &testRecorder{memory: memory}
	for _, importPath := range packages {
		if err := r.record(importPath, outcomes[importPath]); err != nil {
			return err
		}
	}
	r.summary()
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
	outcomes, err := collectTestOutcomes(input, nil, nil)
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

	// Each package is recorded as soon as go test reports it, so a run that
	// is stopped or killed keeps what already finished.
	var recorder *testRecorder
	if memory, reason := request.open(g); memory == nil {
		fmt.Fprintf(os.Stderr, "gograph tests: test memory unavailable (%s); results are not recorded\n", reason)
	} else {
		recorder = &testRecorder{memory: memory}
	}
	var deadline time.Time
	if request.maxTime > 0 {
		deadline = time.Now().Add(request.maxTime)
	}
	failedRun, stopped := false, ""
	for _, args := range invocations {
		if stopped != "" {
			break
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			stopped = fmt.Sprintf("--max-time %s elapsed", request.maxTime)
			break
		}
		fmt.Fprintf(os.Stderr, "gograph tests: go %s\n", strings.Join(args, " "))
		cmd := exec.Command("go", args...)
		cmd.Dir = graphRoot(g)
		cmd.Stderr = os.Stderr
		startInProcessGroup(cmd)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return failCommandf("tests", "run go test: %v", err)
		}
		if err := cmd.Start(); err != nil {
			return failCommandf("tests", "run go test: %v", err)
		}
		var once sync.Once
		stop := func(why string) {
			once.Do(func() {
				stopped = why
				fmt.Fprintf(os.Stderr, "gograph tests: stopping go test: %s; finished packages are recorded\n", why)
				stopProcessGroup(cmd)
			})
		}
		var timer *time.Timer
		if !deadline.IsZero() {
			timer = time.AfterFunc(time.Until(deadline), func() { stop(fmt.Sprintf("--max-time %s elapsed", request.maxTime)) })
		}
		var recordErr error
		_, readErr := collectTestOutcomes(stdout, os.Stdout, func(importPath string, o *testOutcome) {
			if recorder != nil && recordErr == nil {
				recordErr = recorder.record(importPath, o)
			}
			if o.packageFailed && request.stopOnFail {
				stop("--stop-on-fail: " + importPath + " failed")
			}
		})
		if timer != nil {
			timer.Stop()
		}
		if err := cmd.Wait(); err != nil {
			failedRun = true
		}
		if readErr != nil {
			return failCommandf("tests", "read go test output: %v", readErr)
		}
		if recordErr != nil {
			fmt.Fprintf(os.Stderr, "gograph tests: %v\n", recordErr)
		}
	}
	if recorder != nil {
		recorder.summary()
	}
	if stopped != "" {
		return failCommandf("tests", "go test stopped early (%s)", stopped)
	}
	if failedRun {
		return failCommand("tests", "go test failed")
	}
	return 0
}
