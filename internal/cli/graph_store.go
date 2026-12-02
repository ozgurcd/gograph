package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ozgurcd/gograph/internal/buildctx"
	"github.com/ozgurcd/gograph/internal/gitenv"
	"github.com/ozgurcd/gograph/internal/graph"
	"github.com/ozgurcd/gograph/internal/graphstore"
	"github.com/ozgurcd/gograph/internal/search"
)

// preciseFromStore returns the precise graph for ast's exact selected source
// and build context from the shared graph store when another checkout already
// produced it, and otherwise runs enrich on ast and stores the result. Checkouts
// building the same content at the same time build it once. A stored graph is
// used only after it is verified against this checkout's files.
func preciseFromStore(absRoot string, ast *graph.Graph, config buildctx.Config, configErr error, enrich func() error) (*graph.Graph, bool, error) {
	store, ok := graphstore.Open()
	if !ok || configErr != nil {
		return ast, false, enrich()
	}
	toolchain, shareable := storeToolchain(absRoot)
	if !shareable {
		return ast, false, enrich()
	}
	if err := refreshCompleteGraphSourceFingerprint(absRoot, ast, config); err != nil {
		return ast, false, enrich()
	}
	analyzer := graphstore.AnalyzerIdentity(Version) + " toolchain=" + toolchain
	key, ok := graphstore.Key(ast, graph.PrecisionPrecise, analyzer)
	if !ok {
		return ast, false, enrich()
	}
	if stored, ok := loadStoredGraph(store, key, absRoot, ast, config); ok {
		return stored, true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), buildWaitLimit())
	defer cancel()
	unlock, waited, lockErr := store.Lock(ctx, key)
	if lockErr == nil {
		defer unlock()
		if waited {
			if stored, ok := loadStoredGraph(store, key, absRoot, ast, config); ok {
				return stored, true, nil
			}
		}
	}
	if err := enrich(); err != nil {
		return ast, false, err
	}
	if ast.Build == nil || ast.Build.EffectivePrecision() != graph.PrecisionPrecise {
		return ast, false, nil
	}
	sortGraph(ast)
	if err := refreshCompleteGraphSourceFingerprint(absRoot, ast, config); err != nil {
		return ast, false, nil
	}
	if storedKey, ok := graphstore.Key(ast, graph.PrecisionPrecise, analyzer); ok && storedKey == key {
		if data, err := json.Marshal(ast); err == nil {
			if err := store.Save(key, data); err != nil {
				fmt.Fprintf(os.Stderr, "warning: could not store the precise graph for other checkouts: %v\n", err)
			}
		}
	}
	return ast, false, nil
}

// storeToolchain returns the exact Go version the precise analysis type-checks
// with (the standard library comes from that toolchain), and whether the
// checkout's types depend only on inputs the source fingerprint covers. With
// an active go.work or a go.mod replace that points at a local directory,
// types come from source outside the fingerprint, so the graph is not shared.
func storeToolchain(absRoot string) (string, bool) {
	cmd := exec.Command("go", "env", "GOVERSION", "GOWORK")
	cmd.Dir = absRoot
	cmd.Env = gitenv.Clean(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 1 || strings.TrimSpace(lines[0]) == "" {
		return "", false
	}
	if len(lines) > 1 && strings.TrimSpace(lines[1]) != "" {
		return "", false
	}
	modData, err := os.ReadFile(filepath.Join(absRoot, "go.mod"))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(modData), "\n") {
		if _, target, ok := strings.Cut(line, "=>"); ok {
			target = strings.TrimSpace(target)
			if strings.HasPrefix(target, ".") || strings.HasPrefix(target, "/") || filepath.IsAbs(target) {
				return "", false
			}
		}
	}
	identity := strings.TrimSpace(lines[0])
	// Vendored packages are type-checked from vendor/, whose file contents
	// the source fingerprint does not cover (only vendor/modules.txt).
	vendor, err := vendorDigest(absRoot)
	if err != nil {
		return "", false
	}
	if vendor != "" {
		identity += " vendor=" + vendor
	}
	return identity, true
}

// vendorDigest hashes every file under absRoot/vendor, or returns "" when the
// checkout has no vendor directory.
func vendorDigest(absRoot string) (string, error) {
	dir := filepath.Join(absRoot, "vendor")
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", nil
	}
	h := sha256.New()
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		_, _ = io.WriteString(h, filepath.ToSlash(rel)+"\x00"+entry.Type().String()+"\x00")
		if entry.Type().IsRegular() {
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(h, file)
			_ = file.Close()
			if copyErr != nil {
				return copyErr
			}
		} else if entry.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_, _ = io.WriteString(h, target)
		}
		_, _ = h.Write([]byte{0})
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// loadStoredGraph loads key and accepts it only when it is a complete, current
// policy precise graph of the same source and build context as ast, and is
// fresh against this checkout's files.
func loadStoredGraph(store *graphstore.Store, key, absRoot string, ast *graph.Graph, config buildctx.Config) (*graph.Graph, bool) {
	data, ok := store.Load(key)
	if !ok {
		return nil, false
	}
	var stored graph.Graph
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, false
	}
	if !stored.UsesCurrentSourcePolicy() || stored.Build == nil || !stored.Build.Complete ||
		stored.Build.EffectivePrecision() != graph.PrecisionPrecise ||
		stored.Build.SourceFingerprint != ast.Build.SourceFingerprint {
		return nil, false
	}
	// The same selected source and selection inputs; adopt this checkout's
	// location-bound context so freshness is judged against this checkout.
	stored.Root = absRoot
	stored.Build.BuildContextFingerprint = ast.Build.BuildContextFingerprint
	stored.Build.BuildContextInputs = ast.Build.BuildContextInputs
	stored.Build.Selection = ast.Build.Selection
	if search.StaleWithConfig(&stored, absRoot, config).IsStale {
		return nil, false
	}
	return &stored, true
}
