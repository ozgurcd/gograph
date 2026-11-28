package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"
	"github.com/ozgurcd/gograph/internal/graph"
)

const (
	// buildLockFile is held for a whole build of one checkout. A second build
	// waits for it and then reuses the graph if it already fits; a query that
	// finds no graph waits for it instead of failing.
	buildLockFile = ".build.lock"
	// defaultBuildWait bounds every wait for a running build.
	defaultBuildWait = 10 * time.Minute
	buildWaitPoll    = 100 * time.Millisecond
	// buildWaitEnv overrides defaultBuildWait with a Go duration; 0 disables
	// waiting, so the caller fails or builds at once as before.
	buildWaitEnv = "GOGRAPH_BUILD_WAIT"
)

// heldBuildLocks names the checkouts whose build lock this process holds. A
// build reads its own previous graph; on Linux a second flock of the same file
// from this process would block on itself.
var (
	heldBuildLocksMu sync.Mutex
	heldBuildLocks   = map[string]int{}
)

func holdsBuildLock(absRoot string) bool {
	heldBuildLocksMu.Lock()
	defer heldBuildLocksMu.Unlock()
	return heldBuildLocks[absRoot] > 0
}

func adjustHeldBuildLock(absRoot string, delta int) {
	heldBuildLocksMu.Lock()
	defer heldBuildLocksMu.Unlock()
	if heldBuildLocks[absRoot] += delta; heldBuildLocks[absRoot] <= 0 {
		delete(heldBuildLocks, absRoot)
	}
}

func buildWaitLimit() time.Duration {
	value := strings.TrimSpace(os.Getenv(buildWaitEnv))
	if value == "" {
		return defaultBuildWait
	}
	limit, err := time.ParseDuration(value)
	if err != nil || limit < 0 {
		return defaultBuildWait
	}
	return limit
}

func buildLockPath(absRoot string) string {
	return filepath.Join(absRoot, outputDir, buildLockFile)
}

// acquireBuildLock takes the checkout's build lock, waiting up to the build
// wait limit for a build already running. waited reports that another build
// held it, so the caller should check whether that build's graph already fits.
func acquireBuildLock(absRoot string) (unlock func(), waited bool, err error) {
	if err := ensureArtifactDirectory(filepath.Join(absRoot, outputDir)); err != nil {
		return nil, false, err
	}
	path := buildLockPath(absRoot)
	if err := validateArtifactLock(path); err != nil {
		return nil, false, err
	}
	if holdsBuildLock(absRoot) {
		// Nested build in this process (a query's quiet refresh inside a
		// build): the outer build already serializes this checkout.
		return func() {}, false, nil
	}
	lock := flock.New(path, flock.SetPermissions(0o640))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, false, fmt.Errorf("acquiring build lock: %w", err)
	}
	if !locked {
		limit := buildWaitLimit()
		if limit == 0 {
			return nil, false, fmt.Errorf("another gograph build is running in %s (%s=0 disables waiting)", absRoot, buildWaitEnv)
		}
		locked, err = waitForLock(limit, fmt.Sprintf("gograph build: waiting up to %s for the build already running in %s", limit, absRoot), lock.TryLockContext)
		if err != nil || !locked {
			return nil, true, fmt.Errorf("another gograph build in %s did not finish within %s (set %s to wait longer)", absRoot, limit, buildWaitEnv)
		}
		waited = true
	}
	adjustHeldBuildLock(absRoot, 1)
	return func() {
		adjustHeldBuildLock(absRoot, -1)
		_ = lock.Unlock()
	}, waited, nil
}

// waitForRunningBuild waits, within the build wait limit, for a build of
// absRoot that another process is running. It reports whether one was
// running and has finished, so the caller should read the graph again.
func waitForRunningBuild(absRoot string) bool {
	// An MCP server answers at once (its refresher builds a missing graph
	// itself); only CLI commands wait for another process's build.
	if mcpServing.Load() || holdsBuildLock(absRoot) {
		return false
	}
	path := buildLockPath(absRoot)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	lock := flock.New(path, flock.SetPermissions(0o640))
	locked, err := lock.TryRLock()
	if err != nil {
		return false
	}
	if locked {
		_ = lock.Unlock()
		return false
	}
	limit := buildWaitLimit()
	if limit == 0 {
		return false
	}
	locked, err = waitForLock(limit, fmt.Sprintf("gograph: waiting up to %s for the graph build running in %s", limit, absRoot), lock.TryRLockContext)
	if err != nil || !locked {
		return false
	}
	_ = lock.Unlock()
	return true
}

// quietLockWait is how long a lock wait stays silent: another command holds
// the lock only for a moment while it checks for a running build.
const quietLockWait = 200 * time.Millisecond

// mcpServing is set while this process serves MCP.
var mcpServing atomic.Bool

// waitForLock waits up to limit for try to take a lock, printing message on
// stderr only once the wait outlasts quietLockWait.
func waitForLock(limit time.Duration, message string, try func(context.Context, time.Duration) (bool, error)) (bool, error) {
	quiet, cancelQuiet := context.WithTimeout(context.Background(), min(quietLockWait, limit))
	locked, err := try(quiet, buildWaitPoll/4)
	cancelQuiet()
	if locked || limit <= quietLockWait {
		return locked, nil
	}
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return false, err
	}
	fmt.Fprintln(os.Stderr, message)
	ctx, cancel := context.WithTimeout(context.Background(), limit-quietLockWait)
	defer cancel()
	return try(ctx, buildWaitPoll)
}

// concurrentBuildFits reports whether the graph another build just published
// already answers this build request: fresh for the same build context, and
// at least as precise as requested.
func concurrentBuildFits(previous *graph.Graph, precise bool, stale bool) bool {
	if previous == nil || previous.Build == nil || stale {
		return false
	}
	if precise && previous.Build.EffectivePrecision() != graph.PrecisionPrecise {
		return false
	}
	return true
}

// unchangedGraphFits reports whether previous, the published graph, is a
// complete graph of the requested precision written by this analysis version
// with every derived report present, so a build whose source and build context
// are unchanged can keep it without rewriting anything.
func unchangedGraphFits(root string, previous *graph.Graph, precise bool) bool {
	if previous == nil || previous.Build == nil || !previous.Build.Complete || !previous.UsesCurrentSourcePolicy() ||
		previous.Build.AnalysisCacheVersion != graph.CurrentAnalysisCacheVersion {
		return false
	}
	want := graph.PrecisionAST
	if precise {
		want = graph.PrecisionPrecise
	}
	if previous.Build.EffectivePrecision() != want {
		return false
	}
	for _, name := range []string{reportFile, symFile, depsFile, routesFile, sqlFile, errorsFile, configFile, concFile, testsFile} {
		if info, err := os.Lstat(filepath.Join(root, name)); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}
