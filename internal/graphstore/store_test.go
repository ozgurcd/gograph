package graphstore

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/ozgurcd/gograph/internal/graph"
)

func TestStoreReadsLegacyAndBoundsCompressedGraphs(t *testing.T) {
	s := &Store{Dir: t.TempDir(), Max: 1 << 20}
	data := append([]byte(`{"version":"legacy"}`), bytes.Repeat([]byte(" "), 4096)...)
	old := filepath.Join(s.Dir, "key.json")
	if err := os.WriteFile(old, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if g, ok := s.Load("key"); !ok || g.Version != "legacy" {
		t.Fatal("legacy graph did not load")
	}
	if err := s.Save("key", func(w io.Writer) error { _, err := w.Write(data); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("legacy copy remains after replacement: %v", err)
	}
	limit := graph.MaxArtifactBytes
	t.Cleanup(func() { graph.MaxArtifactBytes = limit })
	graph.MaxArtifactBytes = int64(len(data))
	if g, ok := s.Load("key"); !ok || g.Version != "legacy" {
		t.Fatal("graph exactly at the expanded limit should load")
	}
	graph.MaxArtifactBytes--
	if _, ok := s.Load("key"); ok {
		t.Fatal("expanded graph exceeded its limit")
	}
	graph.MaxArtifactBytes = limit
	path := s.entryPath("key")
	packed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, int64(len(packed)-1)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Load("key"); ok {
		t.Fatal("truncated gzip trailer was accepted")
	}
}
