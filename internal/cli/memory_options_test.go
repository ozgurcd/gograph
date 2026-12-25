package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/memorylimit"
)

func TestParseBuildMemoryOptions(t *testing.T) {
	options, err := parseBuildArgs([]string{".", "--precise", "--strict", "--memory-mode=low", "--max-memory=1GiB"})
	if err != nil {
		t.Fatal(err)
	}
	if options.Root != "." || !options.Precise || !options.Strict || options.Memory.Mode != memorylimit.ModeLow || options.Memory.MaxBytes != 1<<30 {
		t.Fatalf("parsed build options = %+v", options)
	}

	for _, args := range [][]string{
		{".", "--strict"},
		{".", "--max-memory=1GiB"},
		{".", "--memory-mode=fast"},
		{".", "--memory-mode=low", "--max-memory=0"},
		{".", "another"},
		{".", "--unknown"},
	} {
		if _, err := parseBuildArgs(args); err == nil {
			t.Errorf("parseBuildArgs(%q) unexpectedly succeeded", args)
		}
	}
}

func TestParseMCPMemoryOptions(t *testing.T) {
	options, err := parseMCPArgs([]string{"--persist-refresh", "--memory-mode", "low", "--max-memory", "1GB", "."})
	if err != nil {
		t.Fatal(err)
	}
	if !options.PersistRefresh || options.Memory.Mode != memorylimit.ModeLow || options.Memory.MaxBytes != 1_000_000_000 {
		t.Fatalf("parsed MCP options = %+v", options)
	}
	if _, err := parseMCPArgs([]string{"--max-memory=1GiB"}); err == nil {
		t.Fatal("MCP max-memory without low mode unexpectedly succeeded")
	}
}

func TestRunBuildPreciseLowMemory(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/lowbuild\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const source = `package lowbuild

type Runner interface { Run() }
type Service struct{}
func (*Service) Run() {}
func Dispatch(r Runner) { r.Run() }
`
	if err := os.WriteFile(filepath.Join(root, "service.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := runBuild([]string{root, "--precise", "--memory-mode=low", "--max-memory=1GiB"}); code != 0 {
		t.Fatalf("runBuild exit code = %d, want 0", code)
	}
	built, err := loadGraph(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := built.Build.EffectivePrecision(); got != graph.PrecisionPrecise {
		t.Fatalf("precision = %q, want %q; warnings=%v", got, graph.PrecisionPrecise, built.Build.Warnings)
	}
	if len(built.Implements) != 1 || built.Implements[0].Concrete != "Service" {
		t.Fatalf("precise implementations = %+v", built.Implements)
	}
}

func TestOptimizeSelectsTheModeOfEveryCommand(t *testing.T) {
	t.Setenv(optimizeEnv, "memory")
	for _, test := range []struct {
		args []string
		want memorylimit.Mode
	}{
		{[]string{"build", "."}, memorylimit.ModeLow},
		{[]string{"--optimize=speed", "build", "."}, memorylimit.ModeSpeed},
		{[]string{"build", ".", "--optimize", "balanced"}, memorylimit.ModeStandard},
		{[]string{"--optimize=speed", "build", ".", "--memory-mode=low"}, memorylimit.ModeLow},
	} {
		options, rest, err := parseProcessOptions(test.args)
		if err != nil {
			t.Fatal(err)
		}
		restore, err := options.apply()
		if err != nil {
			t.Fatal(err)
		}
		// Automatic refreshes, revision graphs, workspaces and MCP start from
		// the same default.
		build, err := parseBuildArgs(rest[1:])
		if err != nil {
			t.Fatal(err)
		}
		if build.Memory.Mode != test.want {
			t.Errorf("%q builds in %s mode, want %s", test.args, build.Memory.Mode, test.want)
		}
		restore()
	}
	if processMode != memorylimit.ModeStandard {
		t.Errorf("the process was left in %s mode", processMode)
	}
	serving, err := parseMCPArgs([]string{".", "--memory-mode=memory", "--max-memory=1GiB"})
	if err != nil || serving.Memory.Mode != memorylimit.ModeLow {
		t.Errorf("MCP options = %+v, %v", serving, err)
	}
}

func TestInvalidOptimizeIsRefusedWithItsName(t *testing.T) {
	for _, test := range []struct{ flag, env, name string }{{"fast", "", "--optimize"}, {"", "fast", optimizeEnv}} {
		t.Setenv(optimizeEnv, test.env)
		restore, err := processOptions{optimize: test.flag}.apply()
		restore()
		if err == nil || !strings.Contains(err.Error(), test.name) || !strings.Contains(err.Error(), "speed, balanced or memory") {
			t.Errorf("flag %q, environment %q: %v", test.flag, test.env, err)
		}
	}
}
