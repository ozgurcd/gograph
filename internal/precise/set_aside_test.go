package precise

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
)

func TestRecordsSetAsideComeBackWithAndWithoutADisk(t *testing.T) {
	var calls []graph.CallEdge
	for line := range 5000 {
		calls = append(calls, graph.CallEdge{CallerSymbolID: "p::A", CalleeRaw: "b.C", File: "a.go", Line: line, Precise: line%2 == 0})
	}
	for name, dir := range map[string]string{"file": t.TempDir(), "no usable directory": filepath.Join(t.TempDir(), "missing")} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", dir)
			aside := setAsideRecords(calls, true)
			defer aside.close()
			if err := aside.wait(); err != nil {
				t.Fatal(err)
			}
			got, err := aside.all()
			if err != nil || !reflect.DeepEqual(got, calls) {
				t.Fatalf("%d records came back, want %d; error %v", len(got), len(calls), err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
				t.Fatalf("files stay behind: %v", left)
			}
		})
	}
}
