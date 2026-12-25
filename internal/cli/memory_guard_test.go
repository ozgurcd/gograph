package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The memory budgets are the largest live heap, in MiB, that any garbage
// collection of the command found on the project of memoryProject. The live
// heap is what gograph holds; unlike the footprint of the process it hardly
// depends on the machine. A command that needs a tenth more fails the test:
// find out what it holds before raising a budget. Lower the budget when a
// change saves memory.
var memoryBudgets = []struct {
	mode string // of --optimize
	args []string
	live int
}{
	{"memory", []string{"build", ".", "--force", "--precise"}, 51},
	{"balanced", []string{"build", ".", "--force", "--precise"}, 54},
	{"speed", []string{"build", ".", "--force", "--precise"}, 54},
	{"balanced", []string{"flow", "--no-tests"}, 18},
	{"balanced", []string{"callers", "Store.Get7"}, 6},
	{"balanced", []string{"plan", "Store.Get7", "--json"}, 9},
	{"balanced", []string{"tests", "Store.Get7", "--format", "go-test"}, 10},
}

func TestMemoryBudgetsAndEqualGraphsInEveryMode(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated project several times")
	}
	bin := buildTestBinary(t)
	root := memoryProject(t)
	var reference []byte
	for _, budget := range memoryBudgets {
		name := budget.mode + " " + strings.Join(budget.args, " ")
		live := 0
		// The heap is measured where a collection happens to end, so the
		// smallest of a few runs is the comparable one.
		for range 3 {
			if got := largestLiveHeap(t, bin, root, budget.mode, budget.args); live == 0 || got < live {
				live = got
			}
		}
		t.Logf("%-50s %4d MiB live, budget %d", name, live, budget.live)
		if live > budget.live+max(1, budget.live/10) {
			t.Errorf("%s holds %d MiB, more than a tenth over its budget of %d MiB", name, live, budget.live)
		}
		if budget.args[0] != "build" {
			continue
		}
		if records := graphRecords(t, root); reference == nil {
			reference = records
		} else if !bytes.Equal(records, reference) {
			t.Errorf("%s builds another graph than %s mode", name, memoryBudgets[0].mode)
		}
	}
}

// collectedHeap finds the live heap after a collection in GODEBUG=gctrace=1.
var collectedHeap = regexp.MustCompile(`(?m)^gc \d+ .* \d+->\d+->(\d+) MB`)

func largestLiveHeap(t *testing.T, bin, root, mode string, args []string) int {
	t.Helper()
	command := exec.Command(bin, append([]string{"--optimize=" + mode}, args...)...)
	command.Dir = root
	command.Env = append(os.Environ(), "GODEBUG=gctrace=1", "GOGC=10", "GOMEMLIMIT=") // measure at every tenth of growth
	var trace bytes.Buffer
	command.Stderr = &trace
	if err := command.Run(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, trace.String())
	}
	largest := 0
	for _, match := range collectedHeap.FindAllStringSubmatch(trace.String(), -1) {
		live, err := strconv.Atoi(match[1])
		if err != nil {
			t.Fatal(err)
		}
		largest = max(largest, live)
	}
	if largest == 0 {
		t.Fatalf("%v: no garbage collection in the trace", args)
	}
	return largest
}

// graphRecords returns the stored graph without what names the run.
func graphRecords(t *testing.T, root string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".gograph", "graph.json"))
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal(err)
	}
	delete(members, "generated_at")
	delete(members, "build")
	data, err = json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// memoryProject writes a project whose shape is that of the repositories that
// need the most memory: one large package with even larger tests, and many
// packages around it.
func memoryProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(name, content string) {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/memory\n\ngo 1.26\n")
	const files, functions = 40, 25
	for file := range files {
		var code, tests strings.Builder
		code.WriteString("package large\n\nimport (\n\t\"errors\"\n\t\"fmt\"\n\t\"strings\"\n)\n\n")
		tests.WriteString("package large\n\nimport \"testing\"\n\n")
		if file == 0 {
			code.WriteString("type Reader interface{ Read(name string) (string, error) }\n\ntype Store struct {\n\tvalues map[string]string\n\tcount  int\n}\n\n")
			code.WriteString("func (s *Store) Read(name string) (string, error) { return s.values[name], nil }\n\n")
		}
		for function := range functions {
			n := file*functions + function
			fmt.Fprintf(&code, `func (s *Store) Get%[1]d(reader Reader, name string) (string, error) {
	value, err := reader.Read(strings.TrimSpace(name))
	if err != nil {
		return "", fmt.Errorf("get %[1]d of %%s: %%w", name, err)
	}
	if s.count += len(value); s.count > %[1]d && value == "" {
		return s.Get%[2]d(reader, name+value)
	}
	switch parts := strings.Split(value, ","); len(parts) {
	case 0:
		return "", errors.New("nothing at %[1]d")
	default:
		s.values[parts[0]] = value
	}
	return value, nil
}

`, n, (n*7+1)%(files*functions))
			fmt.Fprintf(&tests, `func TestGet%[1]d(t *testing.T) {
	store := &Store{values: map[string]string{"a": "b", "c": "d"}}
	for _, test := range []struct {
		name, want string
		fails      bool
	}{{"a", "b", false}, {"c", "d", false}, {"e", "", true}} {
		t.Run(test.name, func(t *testing.T) {
			got, err := store.Get%[1]d(store, test.name)
			if (err != nil) != test.fails {
				t.Fatalf("error %%v for %%s", err, test.name)
			}
			if got != test.want {
				t.Errorf("got %%q, want %%q", got, test.want)
			}
			if again, err := store.Get%[2]d(store, got); err != nil || again == test.want {
				t.Log(again, err, store.count)
			}
		})
	}
}

`, n, (n*3+2)%(files*functions))
		}
		write(fmt.Sprintf("large/code%02d.go", file), code.String())
		write(fmt.Sprintf("large/code%02d_test.go", file), tests.String())
	}
	for pkg := range 60 {
		name := fmt.Sprintf("small%02d", pkg)
		var code strings.Builder
		fmt.Fprintf(&code, "package %s\n\nimport \"example.com/memory/large\"\n\n", name)
		for function := range 20 {
			fmt.Fprintf(&code, "func Use%[1]d(store *large.Store, name string) string {\n\tvalue, _ := store.Get%[2]d(store, name)\n\treturn value\n}\n\n", function, pkg*20%1000+function)
		}
		write(filepath.Join(name, name+".go"), code.String())
	}
	return root
}
