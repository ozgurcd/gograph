package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
	"github.com/ozgurcd/gograph/internal/baseline"
	"github.com/ozgurcd/gograph/internal/gitenv"
	"github.com/ozgurcd/gograph/internal/memorylimit"
)

const (
	// revisionCacheMaxEnv overrides the size cap of .gograph/revs, for
	// example 4GiB; 0 removes the cap.
	revisionCacheMaxEnv = "GOGRAPH_REVS_MAX"
	// defaultRevisionCacheMax is the default size cap of .gograph/revs.
	defaultRevisionCacheMax int64 = 2 << 30
	// revisionSizeSuffix names the marker beside each tree that records its
	// size once, so eviction never walks every extracted tree.
	revisionSizeSuffix = ".size"
	// revisionLockSuffix names the lock beside each tree: commands reading the
	// tree hold it shared, eviction needs it exclusive.
	revisionLockSuffix = ".lock"
	// revisionDirEnv overrides where revision trees are kept; "off" keeps
	// them per checkout in .gograph/revs.
	revisionDirEnv = "GOGRAPH_REVS_DIR"
)

// heldRevisionLocks keeps this process's shared tree locks open until exit.
var (
	heldRevisionLocksMu sync.Mutex
	heldRevisionLocks   = map[string]*flock.Flock{}
)

// revisionCacheRoot returns the directory that holds projectRoot's revision
// trees, and whether it is shared by every worktree and clone path of the
// repository: <user cache>/gograph/revs/<key>, where key hashes the Git
// common directory and the project's path inside the repository, so worktrees
// of one repository share trees and the size cap. GOGRAPH_REVS_DIR picks the
// base directory, and "off" keeps the former per-checkout .gograph/revs.
func revisionCacheRoot(ctx context.Context, projectRoot string) (string, bool, error) {
	local := filepath.Join(projectRoot, filepath.FromSlash(revisionCacheDir))
	base := strings.TrimSpace(os.Getenv(revisionDirEnv))
	if strings.EqualFold(base, "off") {
		return local, false, nil
	}
	if base == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return local, false, nil
		}
		base = filepath.Join(cache, "gograph", "revs")
	}
	cmd := exec.CommandContext(ctx, "git", "-C", projectRoot, "rev-parse", "--path-format=absolute", "--git-common-dir")
	cmd.Env = gitenv.Clean(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return local, false, nil
	}
	common := strings.TrimSpace(string(out))
	if resolved, err := filepath.EvalSymlinks(common); err == nil {
		common = resolved
	}
	subdir, err := baseline.ProjectSubdir(ctx, projectRoot)
	if err != nil {
		return "", false, err
	}
	sum := sha256.Sum256([]byte(common + "\x00" + filepath.ToSlash(subdir)))
	abs, err := filepath.Abs(base)
	if err != nil {
		return "", false, err
	}
	return filepath.Join(abs, hex.EncodeToString(sum[:8])), true, nil
}

// holdRevisionTree takes a shared lock on commit's tree in cacheRoot and keeps
// it until the process exits, so another process's eviction skips the tree.
func holdRevisionTree(cacheRoot, commit string) error {
	path := filepath.Join(cacheRoot, commit+revisionLockSuffix)
	heldRevisionLocksMu.Lock()
	defer heldRevisionLocksMu.Unlock()
	if _, ok := heldRevisionLocks[path]; ok {
		return nil
	}
	// Wait (briefly: eviction holds the lock only to rename the tree away)
	// rather than read a tree that is being removed.
	lock := flock.New(path, flock.SetPermissions(0o644))
	ctx, cancel := context.WithTimeout(context.Background(), revisionLockWait)
	defer cancel()
	locked, err := lock.TryRLockContext(ctx, 20*time.Millisecond)
	if err != nil || !locked {
		return fmt.Errorf("lock revision tree %s: %w", commit, errors.Join(err, ctx.Err()))
	}
	heldRevisionLocks[path] = lock
	return nil
}

// pruneLegacyRevisionCache removes the per-checkout .gograph/revs that
// earlier versions filled, once trees are shared elsewhere. Each tree is
// renamed away under its exclusive lock first, so a command holding it is
// skipped and no reader sees a partly removed tree.
func pruneLegacyRevisionCache(projectRoot string) {
	local := filepath.Join(projectRoot, filepath.FromSlash(revisionCacheDir))
	entries, err := os.ReadDir(local)
	if err != nil {
		return
	}
	var freed int64
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			continue
		}
		size := int64(0)
		if !strings.Contains(name, ".tmp-") {
			size = revisionTreeSize(local, name, false)
		}
		lock := flock.New(filepath.Join(local, strings.SplitN(name, ".tmp-", 2)[0]+revisionLockSuffix), flock.SetPermissions(0o644))
		locked, err := lock.TryLock()
		if err != nil || !locked {
			continue
		}
		doomed := filepath.Join(local, fmt.Sprintf("%s.tmp-evict-%d", name, os.Getpid()))
		renameErr := os.Rename(filepath.Join(local, name), doomed)
		_ = lock.Unlock()
		if renameErr != nil {
			continue
		}
		if os.RemoveAll(doomed) == nil {
			freed += size
		}
	}
	// Size markers go; lock files stay (removing one another process holds
	// would let a third lock a new file), and so does the directory.
	matches, _ := filepath.Glob(filepath.Join(local, "*"+revisionSizeSuffix))
	for _, match := range matches {
		if _, err := os.Stat(strings.TrimSuffix(match, revisionSizeSuffix)); err != nil {
			_ = os.Remove(match)
		}
	}
	if freed > 0 {
		fmt.Fprintf(os.Stderr, "gograph: removed %s of per-checkout revision trees from %s; revision trees are now shared in the user cache (%s=off keeps them per checkout)\n", memorylimit.FormatSize(freed), local, revisionDirEnv)
	}
}

// revisionLockWait bounds the wait for a revision tree's shared lock.
const revisionLockWait = 30 * time.Second

func revisionCacheMax() int64 {
	value := strings.TrimSpace(os.Getenv(revisionCacheMaxEnv))
	if value == "" {
		return defaultRevisionCacheMax
	}
	if value == "0" {
		return 0
	}
	limit, err := memorylimit.ParseSize(value)
	if err != nil || limit <= 0 {
		return defaultRevisionCacheMax
	}
	return limit
}

// markRevisionUsed records that a cached tree was read now, for LRU eviction.
func markRevisionUsed(treeDir string) {
	now := time.Now()
	_ = os.Chtimes(treeDir, now, now)
}

// capRevisionCache records keep's size and removes the least recently used
// other trees until .gograph/revs fits its cap. Failures only leave extra
// trees behind; they never fail the query.
func capRevisionCache(cacheRoot, keep string) {
	limit := revisionCacheMax()
	if limit == 0 {
		return
	}
	entries, err := os.ReadDir(cacheRoot)
	if err != nil {
		return
	}
	type tree struct {
		name string
		size int64
		used time.Time
	}
	var trees []tree
	var total int64
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if strings.Contains(name, ".tmp-") {
			// An extraction or eviction that died part way; an hour is far
			// longer than either takes.
			if time.Since(info.ModTime()) > time.Hour {
				_ = os.RemoveAll(filepath.Join(cacheRoot, name))
			}
			continue
		}
		size := revisionTreeSize(cacheRoot, name, name == keep)
		total += size
		if name != keep {
			trees = append(trees, tree{name: name, size: size, used: info.ModTime()})
		}
	}
	sort.Slice(trees, func(i, j int) bool { return trees[i].used.Before(trees[j].used) })
	for _, t := range trees {
		if total <= limit {
			break
		}
		// A tree another command reads holds a shared lock; skip it.
		lock := flock.New(filepath.Join(cacheRoot, t.name+revisionLockSuffix), flock.SetPermissions(0o644))
		locked, err := lock.TryLock()
		if err != nil || !locked {
			continue
		}
		// Rename first, under the lock: a reader then finds the whole tree or
		// none (and extracts it again), never a partly removed one.
		doomed := filepath.Join(cacheRoot, fmt.Sprintf("%s.tmp-evict-%d", t.name, os.Getpid()))
		renameErr := os.Rename(filepath.Join(cacheRoot, t.name), doomed)
		if renameErr == nil {
			_ = os.Remove(filepath.Join(cacheRoot, t.name+revisionSizeSuffix))
		}
		_ = lock.Unlock()
		if renameErr != nil {
			continue
		}
		_ = os.RemoveAll(doomed)
		total -= t.size
		fmt.Fprintf(os.Stderr, "gograph: removed the least recently used revision tree %s to keep %s under %s (%s)\n", t.name, cacheRoot, memorylimit.FormatSize(limit), revisionCacheMaxEnv)
	}
}

// revisionTreeSize returns the recorded size of one tree, measuring and
// recording it when there is no marker or refresh is set (the tree just built).
func revisionTreeSize(cacheRoot, name string, refresh bool) int64 {
	marker := filepath.Join(cacheRoot, name+revisionSizeSuffix)
	if !refresh {
		if data, err := os.ReadFile(marker); err == nil {
			if size, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil && size >= 0 {
				return size
			}
		}
	}
	var size int64
	_ = filepath.WalkDir(filepath.Join(cacheRoot, name), func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil {
				size += info.Size()
			}
		}
		return nil
	})
	_ = os.WriteFile(marker, []byte(strconv.FormatInt(size, 10)+"\n"), 0o644)
	return size
}
