package cli

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/sourcefs"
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
	// The meta file describes graph.json's size and time; without graph.json
	// it can never match, so it goes too.
	_ = os.Remove(filepath.Join(root, filepath.FromSlash(graphMetaFile)))
	return os.Remove(plain)
}

// readCompressedGraph reads graph.json.gz through the confined reader and
// returns the decompressed JSON, refusing more than graph.MaxArtifactBytes.
func readCompressedGraph(reader *sourcefs.Reader) ([]byte, error) {
	packed, err := reader.ReadRegularFileLimit(compressedGraphFile, graph.MaxArtifactBytes)
	if err != nil {
		return nil, err
	}
	unpacked, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", compressedGraphFile, err)
	}
	defer func() { _ = unpacked.Close() }()
	data, err := io.ReadAll(io.LimitReader(unpacked, graph.MaxArtifactBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", compressedGraphFile, err)
	}
	if int64(len(data)) > graph.MaxArtifactBytes {
		return nil, fmt.Errorf("%s holds more than %d bytes", compressedGraphFile, graph.MaxArtifactBytes)
	}
	return data, nil
}
