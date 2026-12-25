package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/graphstore"
	"github.com/ozgurcd/gograph/internal/report"
	"github.com/ozgurcd/gograph/internal/search"
)

const (
	artifactLockFile    = ".artifacts.lock"
	artifactLockTimeout = 30 * time.Second
	artifactLockRetry   = 25 * time.Millisecond
	graphReportCount    = 9
)

// graphPublication describes the graph that should remain active after a
// publication attempt. Graph may be an already-persisted graph that won a
// concurrent publication race. Published reports whether candidate was
// committed by this call.
type graphPublication struct {
	Graph     *graph.Graph
	Published bool
}

type artifactPublicationMode uint8

const (
	manualArtifactPublication artifactPublicationMode = iota
	refreshArtifactPublication
)

// artifactPayload writes one artifact. Artifacts are rendered one at a time
// while they are staged, so their contents never share memory.
type artifactPayload struct {
	relPath string
	write   func(io.Writer) error
}

type stagedArtifact struct {
	finalPath string
	tempPath  string
}

// publishGraphArtifacts serializes every gograph writer, re-checks the source
// and persisted graph under that lock, then stages a complete graph/report
// bundle. Reports are replaced first and graph.json is replaced last, making
// graph.json the publication commit marker.
//
// Background MCP refreshes adopt a fresh graph of equal or richer quality that
// another process already published. An explicit manual build remains
// authoritative and may intentionally replace a precise graph with AST output,
// preserving the established `gograph build` behavior. The one exception is a
// failed manual precise retry: it cannot replace a still-fresh precise graph
// with precise_fallback metadata.
func publishGraphArtifacts(root string, candidate *graph.Graph, mode artifactPublicationMode) (result graphPublication, err error) {
	return publishGraphArtifactsWithFreshness(root, candidate, mode, search.Stale)
}

func publishGraphArtifactsWithFreshness(root string, candidate *graph.Graph, mode artifactPublicationMode, freshness func(*graph.Graph, string) search.StaleResult) (graphPublication, error) {
	return publishGraphArtifactsWithFreshnessContext(context.Background(), root, candidate, mode, freshness)
}

func publishGraphArtifactsWithFreshnessContext(parent context.Context, root string, candidate *graph.Graph, mode artifactPublicationMode, freshness func(*graph.Graph, string) search.StaleResult) (result graphPublication, err error) {
	return publishWithPrevious(parent, root, candidate, mode, freshness, graphSnapshot{})
}

// A query, its automatic rebuild and publication can share one decoded graph.
// Observe file identity before reading so a concurrent rename invalidates reuse.
type graphSnapshot struct {
	g    *graph.Graph
	info os.FileInfo
	// summarized marks g as a summary holding only what publication compares;
	// baseline is then the full graph's baseline.
	summarized bool
	baseline   *graph.GraphBaseline
}

// summary drops the records of the decoded graph, which is as large as the
// graph being built, and keeps what publication needs of it.
func (s graphSnapshot) summary() graphSnapshot {
	if s.g == nil || s.summarized {
		return s
	}
	s.baseline = graphBaseline(s.g)
	s.summarized = true
	files := make([]graph.FileNode, len(s.g.Files))
	for i, file := range s.g.Files {
		files[i] = graph.FileNode{Path: file.Path, PackageName: file.PackageName, ContentDigest: file.ContentDigest}
	}
	s.g = &graph.Graph{
		Root: s.g.Root, GeneratedAt: s.g.GeneratedAt, Files: files, Build: s.g.Build,
		InactiveFiles: inactiveDigestsOnly(s.g.InactiveFiles),
	}
	return s
}

func (s graphSnapshot) current(root string) graphSnapshot {
	info := graphArtifactInfo(filepath.Join(root, graphFile))
	if s.g != nil && s.g.Root == root && info != nil && !graphArtifactChanged(s.info, info) {
		return s
	}
	g, _ := loadPreviousGraph(root)
	return graphSnapshot{g: g, info: info}
}

func publishWithPrevious(parent context.Context, root string, candidate *graph.Graph, mode artifactPublicationMode, freshness func(*graph.Graph, string) search.StaleResult, snapshot graphSnapshot) (result graphPublication, err error) {
	if err := parent.Err(); err != nil {
		return graphPublication{}, err
	}
	if candidate == nil {
		return graphPublication{}, fmt.Errorf("cannot publish a nil graph")
	}
	if !candidate.UsesCurrentSourcePolicy() {
		return graphPublication{}, fmt.Errorf("cannot publish graph without the current repository source policy")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return graphPublication{}, fmt.Errorf("resolving publication root: %w", err)
	}
	// Publication may retry a graph already held by active queries.
	// Only the private copy may acquire root/baseline publication metadata.
	copyOfCandidate := *candidate
	candidate = &copyOfCandidate
	candidate.Root = absRoot

	outDir := filepath.Join(absRoot, outputDir)
	if err := ensureArtifactDirectory(outDir); err != nil {
		return graphPublication{}, err
	}

	lockPath := filepath.Join(outDir, artifactLockFile)
	if err := validateArtifactLock(lockPath); err != nil {
		return graphPublication{}, err
	}

	// Everything that scales with the graph (loading the previous graph,
	// its baseline, rendering and staging the reports) runs before the
	// publication lock, so concurrent publishers (CLI builds, MCP refreshes)
	// hold it only to re-check freshness and rename the staged files.
	if stale := freshness(candidate, absRoot); stale.IsStale {
		return graphPublication{}, fmt.Errorf("refusing to publish stale graph (%d freshness changes)", stale.ChangeCount())
	}
	keepPrevious := func(previous *graph.Graph) bool {
		if previous == nil || freshness(previous, absRoot).IsStale {
			return false
		}
		quality := compareGraphPublicationQuality(previous, candidate)
		keepForRefresh := mode == refreshArtifactPublication && quality >= 0
		keepPreciseAfterFailedManualRetry := mode == manualArtifactPublication &&
			previous.Build.EffectivePrecision() == graph.PrecisionPrecise &&
			candidate.Build.EffectivePrecision() == graph.PrecisionFallback
		return keepForRefresh || keepPreciseAfterFailedManualRetry
	}
	snapshot = snapshot.current(absRoot)
	if keepPrevious(snapshot.g) {
		if !snapshot.summarized {
			return graphPublication{Graph: snapshot.g}, nil
		}
		previous, err := loadGraph(absRoot)
		if err != nil {
			return graphPublication{}, fmt.Errorf("reading the graph to keep: %w", err)
		}
		return graphPublication{Graph: previous}, nil
	}
	snapshot = snapshot.summary()
	candidate.Baseline = snapshot.baseline
	if err := parent.Err(); err != nil {
		return graphPublication{}, err
	}
	staged, err := stageGraphArtifacts(parent, absRoot, graphArtifacts(candidate))
	if err != nil {
		return graphPublication{}, err
	}
	defer cleanupStagedArtifacts(staged)

	lock := flock.New(lockPath, flock.SetPermissions(0o640))
	ctx, cancel := context.WithTimeout(parent, artifactLockTimeout)
	defer cancel()
	locked, lockErr := lock.TryLockContext(ctx, artifactLockRetry)
	if lockErr != nil {
		return graphPublication{}, fmt.Errorf("acquiring artifact publication lock: %w", lockErr)
	}
	if !locked {
		return graphPublication{}, fmt.Errorf("acquiring artifact publication lock: another gograph process held %s for over %s (a build or MCP refresh publishing this checkout): %w", lockPath, artifactLockTimeout, ctx.Err())
	}
	defer func() {
		if unlockErr := lock.Unlock(); unlockErr != nil && err == nil {
			err = fmt.Errorf("releasing artifact publication lock: %w", unlockErr)
		}
	}()

	// Sources can change while reports are rendered and staged. Do not make a
	// known-stale candidate visible; the caller can rebuild and retry.
	if stale := freshness(candidate, absRoot); stale.IsStale {
		return graphPublication{}, fmt.Errorf("source changed while staging graph artifacts (%d freshness changes)", stale.ChangeCount())
	}
	// Recheck after taking the lock, including same-size replacements with
	// identical timestamps. Only a concurrent change requires another decode.
	if graphArtifactChanged(snapshot.info, graphArtifactInfo(filepath.Join(absRoot, graphFile))) {
		current, currentErr := loadGraph(absRoot)
		if currentErr != nil {
			current = nil
		}
		if keepPrevious(current) {
			return graphPublication{Graph: current}, nil
		}
	}
	// Once the commit starts, finish the artifact set. Cancellation must not
	// intentionally leave only a prefix of the staged set installed.
	if err := parent.Err(); err != nil {
		return graphPublication{}, err
	}
	for _, artifact := range staged {
		if err := os.Rename(artifact.tempPath, artifact.finalPath); err != nil {
			return graphPublication{}, fmt.Errorf("committing %s: %w", filepath.Base(artifact.finalPath), err)
		}
		artifact.tempPath = ""
	}
	writeGraphMeta(absRoot, candidate)
	_ = os.Remove(filepath.Join(absRoot, retiredSymbolsFile))
	if err := syncDirectory(outDir); err != nil {
		return graphPublication{}, fmt.Errorf("syncing artifact directory: %w", err)
	}
	return graphPublication{Graph: candidate, Published: true}, nil
}

// ensureArtifactDirectory refuses a repository-provided link or special file
// at .gograph before any lock, temporary artifact, or final report is opened.
// Publication supports an explicitly symlinked repository root, but the
// artifact directory beneath it must be a real directory.
func ensureArtifactDirectory(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if err := os.Mkdir(path, 0o750); err != nil {
			if !os.IsExist(err) {
				return fmt.Errorf("creating artifact directory: %w", err)
			}
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return fmt.Errorf("inspecting artifact directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("refusing unsafe artifact directory %s: mode %s is not a real directory", path, info.Mode())
	}
	return nil
}

// validateArtifactLock prevents flock's create/open from following a
// repository-provided link. An absent lock is expected and will be created by
// flock; an existing entry must be a regular file.
func validateArtifactLock(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspecting artifact lock: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("refusing unsafe artifact lock %s: mode %s is not a regular file", path, info.Mode())
	}
	return nil
}

func graphBaseline(previous *graph.Graph) *graph.GraphBaseline {
	if previous == nil {
		return nil
	}
	return &graph.GraphBaseline{
		OrphanCount:   len(search.ReachableOrphans(previous)),
		CouplingEdges: len(previous.Imports),
	}
}

// compareGraphPublicationQuality returns a positive value when left is richer,
// a negative value when right is richer, and zero when their durable analysis
// quality is equivalent.
func compareGraphPublicationQuality(left, right *graph.Graph) int {
	leftPrecision := graphPrecisionRank(left)
	rightPrecision := graphPrecisionRank(right)
	if leftPrecision != rightPrecision {
		return leftPrecision - rightPrecision
	}
	leftComplete, rightComplete := 0, 0
	leftParsed, rightParsed := 0, 0
	if left != nil && left.Build != nil {
		if left.Build.Complete {
			leftComplete = 1
		}
		leftParsed = left.Build.ParsedFiles
	}
	if right != nil && right.Build != nil {
		if right.Build.Complete {
			rightComplete = 1
		}
		rightParsed = right.Build.ParsedFiles
	}
	if leftComplete != rightComplete {
		return leftComplete - rightComplete
	}
	return leftParsed - rightParsed
}

func graphPrecisionRank(g *graph.Graph) int {
	if g == nil {
		return 0
	}
	switch g.Build.EffectivePrecision() {
	case graph.PrecisionPrecise:
		return 3
	case graph.PrecisionFallback:
		return 2
	default:
		return 1
	}
}

func graphArtifacts(g *graph.Graph) []artifactPayload {
	text := func(generate func(*graph.Graph) string) func(io.Writer) error {
		return func(w io.Writer) error {
			_, err := io.WriteString(w, generate(g))
			return err
		}
	}
	// Keep graph.json last: consumers use it as the commit marker for the
	// preceding derived reports.
	return []artifactPayload{
		{relPath: reportFile, write: text(report.GenerateIndex)},
		{relPath: symFile, write: text(report.GenerateSymbols)},
		{relPath: depsFile, write: text(report.GenerateDeps)},
		{relPath: routesFile, write: text(report.GenerateRoutes)},
		{relPath: sqlFile, write: text(report.GenerateSQL)},
		{relPath: errorsFile, write: text(report.GenerateErrors)},
		{relPath: configFile, write: text(report.GenerateConfig)},
		{relPath: concFile, write: text(report.GenerateConcurrency)},
		{relPath: testsFile, write: text(report.GenerateTests)},
		{relPath: graphFile, write: func(w io.Writer) error { return writeGraphJSON(w, g) }},
	}
}

func writeGraphJSON(w io.Writer, g *graph.Graph) error {
	limited := &graphstore.LimitWriter{W: w, Max: graph.MaxArtifactBytes}
	if err := g.Encode(limited); err != nil {
		return fmt.Errorf("encoding graph.json: %w", err)
	}
	if limited.Size > limited.Max {
		return fmt.Errorf("encoding graph.json: artifact size %d bytes exceeds safety limit %d bytes; %s", limited.Size, limited.Max, artifactLimitHint())
	}
	return nil
}

func stageGraphArtifacts(ctx context.Context, root string, payloads []artifactPayload) ([]stagedArtifact, error) {
	staged := make([]stagedArtifact, 0, len(payloads))
	for _, payload := range payloads {
		if err := ctx.Err(); err != nil {
			cleanupStagedArtifacts(staged)
			return nil, err
		}
		finalPath := filepath.Join(root, payload.relPath)
		tempPath, err := stageFile(finalPath, payload.write, 0o640)
		if err != nil {
			cleanupStagedArtifacts(staged)
			return nil, fmt.Errorf("staging %s: %w", filepath.Base(finalPath), err)
		}
		staged = append(staged, stagedArtifact{finalPath: finalPath, tempPath: tempPath})
	}
	return staged, nil
}

func cleanupStagedArtifacts(staged []stagedArtifact) {
	for _, artifact := range staged {
		if artifact.tempPath != "" {
			_ = os.Remove(artifact.tempPath)
		}
	}
}

func stageBytes(path string, data []byte, mode os.FileMode) (string, error) {
	return stageFile(path, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}, mode)
}

func stageFile(path string, write func(io.Writer) error, mode os.FileMode) (string, error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	failed := true
	defer func() {
		_ = tmp.Close()
		if failed {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return "", err
	}
	if err := write(tmp); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	failed = false
	return tmpPath, nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = directory.Close() }()
	// Directory fsync is not supported by every target filesystem (notably
	// Windows). The individual files were already synced before rename, so keep
	// this as the same best-effort durability step writeJSON historically used.
	_ = directory.Sync()
	return nil
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tempPath, err := stageBytes(path, data, 0o640)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tempPath) }()
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}
