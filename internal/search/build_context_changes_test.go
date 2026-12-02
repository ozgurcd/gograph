package search_test

import (
	"reflect"
	"testing"

	"github.com/ozgurcd/gograph/internal/search"
)

func TestBuildContextChangesNamesDifferingInputs(t *testing.T) {
	recorded := map[string]string{"GOOS": "darwin", "GOPATH": "/home/a/go", "build tags": "integration", "GOARCH": "arm64"}
	current := map[string]string{"GOOS": "linux", "GOPATH": "/home/a/go", "build tags": "", "GOARCH": "arm64", "new input": "x"}
	got := search.BuildContextChanges(recorded, current)
	want := []string{"GOOS was darwin, now linux", "build tags was integration, now (empty)"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("changes = %q, want %q", got, want)
	}
	if got := search.BuildContextChanges(nil, current); got != nil {
		t.Fatalf("a graph without recorded inputs names no change, got %q", got)
	}
}
