package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Names that differ only by case are different declarations: a spelling that
// matches one of them case-sensitively selects only its callers.
func TestCallersPreferExactCase(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/cc\n\ngo 1.22\n",
		"m/m.go": `package m

type Memory struct{}

func (Memory) key() string { return "k" }

func (Memory) Key() string { return "K" }

func Lower(m Memory) string { return m.key() }

func Upper(m Memory) string { return m.Key() }

func store() int { return 1 }

func Store() int { return 2 }

func UseStore() int { return store() }

func UseStoreUpper() int { return Store() }
`,
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	for _, build := range [][]string{{"build", ".", "--force"}, {"build", ".", "--precise", "--force"}} {
		if _, stderr, code := run(build...); code != 0 {
			t.Fatalf("%v: %s", build, stderr)
		}
		cases := []struct{ query, want, not string }{
			{"Memory.key", "Lower", "Upper"},
			{"Memory.Key", "Upper", "Lower"},
			{"store", "UseStore ", "UseStoreUpper"},
			{"Store", "UseStoreUpper", "UseStore "},
		}
		for _, c := range cases {
			out, stderr, code := run("callers", c.query)
			if code != 0 || !strings.Contains(out, c.want) || strings.Contains(out, c.not) {
				t.Fatalf("%v callers %s: want %s without %s: out=%s err=%s", build, c.query, c.want, c.not, out, stderr)
			}
		}
		out, stderr, _ := run("callers", "memory.KEY")
		if !strings.Contains(out, "Lower") || !strings.Contains(out, "Upper") || !strings.Contains(stderr, "matches 2 declarations") {
			t.Fatalf("%v a spelling matching neither case covers both: out=%s err=%s", build, out, stderr)
		}
	}
}
