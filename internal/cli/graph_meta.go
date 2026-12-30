package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

// graphMetaFile holds the part of graph.json a no-op build needs (build
// metadata and file digests), so `gograph build` can tell that the graph is
// current without decoding the whole graph.
const graphMetaFile = ".gograph/graph.meta.json"

// maxGraphMetaBytes bounds the sidecar read; it holds one entry per file.
const maxGraphMetaBytes = 64 << 20

// graphMeta is valid only for the graph.json whose size and modification
// time it records; any other graph.json (a later publication, a crash between
// the two writes, an older gograph) makes it unusable.
type graphMeta struct {
	// GraphSize has another name since the index holds tables: earlier
	// versions cannot read those, and must not find the graph current.
	GraphSize    int64                `json:"index_size"`
	OldGraphSize int64                `json:"graph_size,omitempty"`
	GraphModTime int64                `json:"graph_mod_time_unix_nano"`
	GeneratedAt  time.Time            `json:"generated_at"`
	Files        []fileDigest         `json:"files"`
	Build        *graph.BuildMetadata `json:"build"`
	// Inactive carries the inactive files' paths and digests (no symbols),
	// enough for the freshness check.
	Inactive []graph.InactiveFile `json:"inactive_files,omitempty"`
	// Sections locates the members of graph.json, so a query can read only
	// those it needs. Absent in sidecars of older versions.
	Sections map[string]graph.Section `json:"sections,omitempty"`
}

// Keep the graph's field names so old and new sidecars are interchangeable.
type fileDigest struct {
	Path          string `json:"path"`
	PackageName   string `json:"package_name"` // identifies inactive variants in this directory
	ContentDigest string `json:"content_digest"`
}

// inactiveDigestsOnly copies files without their symbols.
func inactiveDigestsOnly(files []graph.InactiveFile) []graph.InactiveFile {
	out := make([]graph.InactiveFile, 0, len(files))
	for _, file := range files {
		file.Symbols = nil
		out = append(out, file)
	}
	return out
}

// writeGraphMeta records the sidecar of the graph.json just published under
// absRoot. Failure only costs speed: the sidecar is removed and the next
// no-op check decodes graph.json.
func writeGraphMeta(absRoot string, g *graph.Graph) {
	metaPath := filepath.Join(absRoot, graphMetaFile)
	info, err := os.Lstat(filepath.Join(absRoot, graphFile))
	if err != nil || !info.Mode().IsRegular() {
		_ = os.Remove(metaPath)
		return
	}
	files := make([]fileDigest, len(g.Files))
	for i, file := range g.Files {
		files[i] = fileDigest{Path: file.Path, PackageName: file.PackageName, ContentDigest: file.ContentDigest}
	}
	// Without sections a query only loses the shortcut: it reads all of graph.json.
	sections, _ := scanGraphSections(absRoot)
	data, err := json.Marshal(graphMeta{
		Sections:  sections,
		GraphSize: info.Size(), GraphModTime: info.ModTime().UnixNano(),
		GeneratedAt: g.GeneratedAt, Files: files, Build: g.Build,
		Inactive: inactiveDigestsOnly(g.InactiveFiles),
	})
	if err != nil {
		_ = os.Remove(metaPath)
		return
	}
	temp, err := stageBytes(metaPath, data, 0o640)
	if err != nil {
		_ = os.Remove(metaPath)
		return
	}
	if err := os.Rename(temp, metaPath); err != nil {
		_ = os.Remove(temp)
		_ = os.Remove(metaPath)
	}
}

// addMissingSections upgrades the sidecar of an older build in place, so a
// current graph gains section reads without a rebuild. Failure changes nothing.
func addMissingSections(absRoot string) {
	_, meta := loadGraphMetaSections(absRoot)
	if meta == nil || len(meta.Sections) > 0 {
		return
	}
	sections, err := scanGraphSections(absRoot)
	if err != nil {
		return
	}
	meta.Sections = sections
	data, err := json.Marshal(meta)
	if err != nil {
		return
	}
	metaPath := filepath.Join(absRoot, graphMetaFile)
	temp, err := stageBytes(metaPath, data, 0o640)
	if err != nil {
		return
	}
	if err := os.Rename(temp, metaPath); err != nil {
		_ = os.Remove(temp)
	}
}

func scanGraphSections(absRoot string) (map[string]graph.Section, error) {
	reader, err := sourcefs.Open(absRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	var sections map[string]graph.Section
	err = reader.StreamRegularFileLimit(graphFile, graph.MaxArtifactBytes, func(input io.Reader) error {
		var scanErr error
		sections, scanErr = graph.ScanSections(input)
		return scanErr
	})
	return sections, err
}

// loadGraphMeta returns a graph holding only the build metadata and files of
// absRoot's graph.json, read from the sidecar, or nil when the sidecar does
// not describe the current graph.json.
func loadGraphMeta(absRoot string) *graph.Graph {
	g, _ := loadGraphMetaSections(absRoot)
	return g
}

// loadGraphMetaSections is loadGraphMeta plus the recorded sidecar, whose
// size, time and sections identify and locate graph.json's content.
func loadGraphMetaSections(absRoot string) (*graph.Graph, *graphMeta) {
	reader, err := sourcefs.Open(absRoot)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = reader.Close() }()
	data, err := reader.ReadRegularFileLimit(graphMetaFile, maxGraphMetaBytes)
	if err != nil {
		return nil, nil
	}
	var meta graphMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, nil
	}
	if meta.GraphSize == 0 {
		meta.GraphSize = meta.OldGraphSize
	}
	info, err := os.Lstat(filepath.Join(absRoot, graphFile))
	if err != nil || !info.Mode().IsRegular() || info.Size() != meta.GraphSize || info.ModTime().UnixNano() != meta.GraphModTime {
		return nil, nil
	}
	files := make([]graph.FileNode, len(meta.Files))
	for i, file := range meta.Files {
		files[i] = graph.FileNode{Path: file.Path, PackageName: file.PackageName, ContentDigest: file.ContentDigest}
	}
	g := &graph.Graph{Root: absRoot, GeneratedAt: meta.GeneratedAt, Files: files, Build: meta.Build, InactiveFiles: meta.Inactive}
	if !g.UsesCurrentSourcePolicy() {
		return nil, nil
	}
	return g, &meta
}
