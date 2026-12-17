package cli

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// compressedGraphFile is where a --rev tree keeps its graph. Revision graphs
// are a private cache, and JSON compresses about tenfold, so a tree costs
// little more than its source and many more revisions fit GOGRAPH_REVS_MAX.
const compressedGraphFile = graphFile + ".gz"

// compressRevisionGraph replaces root's graph.json with graph.json.gz. The
// compressed file is published before graph.json is removed, so a concurrent
// reader always finds one of them. It does nothing when there is no
// graph.json (already compressed, or no graph).
func compressRevisionGraph(root string) error {
	plain := filepath.Join(root, filepath.FromSlash(graphFile))
	info, err := os.Lstat(plain)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", plain)
	}
	data, err := os.ReadFile(plain)
	if err != nil {
		return err
	}
	var packed bytes.Buffer
	writer, err := gzip.NewWriterLevel(&packed, gzip.BestSpeed)
	if err != nil {
		return err
	}
	if _, err := writer.Write(data); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	target := filepath.Join(root, filepath.FromSlash(compressedGraphFile))
	temp, err := stageBytes(target, packed.Bytes(), 0o640)
	if err != nil {
		return err
	}
	if err := os.Rename(temp, target); err != nil {
		_ = os.Remove(temp)
		return err
	}
	// The sidecars describe graph.json's size and time; without graph.json
	// they can never match, so they go too.
	_ = os.Remove(filepath.Join(root, filepath.FromSlash(graphMetaFile)))
	_ = os.Remove(filepath.Join(root, filepath.FromSlash(retiredSymbolsFile)))
	return os.Remove(plain)
}
