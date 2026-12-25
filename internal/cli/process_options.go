package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/memorylimit"
	"github.com/ozgurcd/gograph/internal/rootfind"
)

// processOptions are the global flags that set up the process before any
// command runs.
type processOptions struct {
	root            string
	maxArtifactSize string
	optimize        string
	timings         bool
}

// parseProcessOptions removes the process flags from args. Arguments after
// "--" belong to the command and are left alone.
func parseProcessOptions(args []string) (processOptions, []string, error) {
	var options processOptions
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		name, value, assigned := strings.Cut(args[i], "=")
		var target *string
		switch {
		case args[i] == "--":
			return options, append(rest, args[i:]...), nil
		case args[i] == "--timings":
			options.timings = true
			continue
		case name == "--root":
			target = &options.root
		case name == "--max-artifact-size":
			target = &options.maxArtifactSize
		case name == "--optimize":
			target = &options.optimize
		default:
			rest = append(rest, args[i])
			continue
		}
		if !assigned && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
			value = args[i]
		}
		if value == "" {
			return options, args, fmt.Errorf("%s requires a value", name)
		}
		*target = value
	}
	return options, rest, nil
}

// apply puts the options into effect and returns how to undo them, for
// callers that run several commands in one process.
func (o processOptions) apply() (restore func(), err error) {
	limit := graph.MaxArtifactBytes
	restore = func() { graph.MaxArtifactBytes = limit }
	mode, err := optimizeMode(o.optimize)
	if err != nil {
		return restore, err
	}
	previousMode := processMode
	processMode = mode
	controller, err := memorylimit.Apply(memorylimit.Policy{Mode: mode, Query: true})
	if err != nil {
		return restore, err
	}
	restore = func() {
		graph.MaxArtifactBytes = limit
		processMode = previousMode
		controller.Restore()
	}
	restoreProcess := restore
	if o.maxArtifactSize != "" {
		requested, err := graph.ParseArtifactByteLimit(o.maxArtifactSize)
		if err != nil {
			return restore, fmt.Errorf("--max-artifact-size: %w", err)
		}
		graph.MaxArtifactBytes = requested
	} else if err := graph.ArtifactLimitError(); err != nil {
		return restore, err
	}
	resetTimings(o.timings)
	parentProjectNoted = false
	if o.root == "" {
		return restore, nil
	}
	root, err := filepath.Abs(o.root)
	if err != nil {
		return restore, fmt.Errorf("--root %s: %w", o.root, err)
	}
	if !rootfind.IsProjectRoot(root) {
		return restore, fmt.Errorf("--root %s: not a project directory: it has neither go.mod nor .git", root)
	}
	// Every command resolves its project from the working directory, so the
	// selected root becomes that directory (as with git -C).
	previous, err := os.Getwd()
	if err != nil {
		return restore, fmt.Errorf("--root %s: %w", root, err)
	}
	if err := os.Chdir(root); err != nil {
		return restore, fmt.Errorf("--root %s: %w", root, err)
	}
	// Keep the caller's spelling of a linked path; os.Getwd reads PWD.
	pwd, hadPWD := os.LookupEnv("PWD")
	_ = os.Setenv("PWD", root)
	return func() {
		restoreProcess()
		_ = os.Chdir(previous)
		if hadPWD {
			_ = os.Setenv("PWD", pwd)
		} else {
			_ = os.Unsetenv("PWD")
		}
	}, nil
}

var parentProjectNoted bool

// workingProjectRoot returns the project of the working directory. When that
// is a parent directory it says so once on stderr, because the answer then
// covers more than the caller's directory; --json keeps stderr empty.
func workingProjectRoot() string {
	done := startPhase("root lookup", "")
	root := rootfind.FindRepositoryRoot()
	done()
	if parentProjectNoted || root == "." {
		return root
	}
	parentProjectNoted = true
	if timings.enabled {
		reportTiming("root %s", root)
	}
	if directory, err := os.Getwd(); err == nil && directory != root && !jsonMode {
		fmt.Fprintf(os.Stderr, "gograph: using the project at %s, a parent of this directory; --root <dir> selects another\n", root)
	}
	return root
}

// timings is the state of --timings. Commands load graphs on one goroutine.
var timings struct {
	enabled bool
	out     io.Writer
	start   time.Time
	depth   int
	phases  time.Duration
}

func resetTimings(enabled bool) {
	timings.enabled, timings.out, timings.start = enabled, os.Stderr, time.Now()
	timings.depth, timings.phases = 0, 0
}

func reportTiming(format string, values ...any) {
	_, _ = fmt.Fprintf(timings.out, "gograph timing: "+format+"\n", values...)
}

// startPhase reports the start of a phase, so a killed command shows where it
// was, and returns the function that reports its end.
func startPhase(name, detail string) func() {
	if !timings.enabled {
		return func() {}
	}
	if detail != "" {
		detail = " (" + detail + ")"
	}
	indent := strings.Repeat("  ", timings.depth)
	reportTiming("%s%s started%s", indent, name, detail)
	timings.depth++
	start := time.Now()
	return func() {
		elapsed := time.Since(start)
		timings.depth--
		if timings.depth == 0 {
			timings.phases += elapsed
		}
		reportTiming("%s%s %s", indent, name, formatElapsed(elapsed))
	}
}

// finishTimings reports what the phases do not cover: the query itself.
func finishTimings() {
	if !timings.enabled {
		return
	}
	total := time.Since(timings.start)
	reportTiming("query %s", formatElapsed(total-timings.phases))
	reportTiming("total %s", formatElapsed(total))
}

func formatElapsed(elapsed time.Duration) string {
	return elapsed.Round(100 * time.Microsecond).String()
}

// indexDetail names the graph file below absRoot and its size.
func indexDetail(absRoot string) string {
	if !timings.enabled {
		return ""
	}
	path := filepath.Join(absRoot, graphFile)
	info, err := os.Stat(path)
	if err != nil {
		return path
	}
	return fmt.Sprintf("%s, %.1f MiB", path, float64(info.Size())/(1<<20))
}

// artifactLimitHint names the settings that raise the artifact limit.
func artifactLimitHint() string {
	return fmt.Sprintf("the limit is %s; raise it for one command with --max-artifact-size, or for all with %s (up to 8 GiB)", graph.ArtifactLimitPhrase(), graph.EnvMaxArtifactBytes)
}
