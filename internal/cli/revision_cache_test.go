package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func TestRevisionCacheKeepsUnderItsCapByEvictingLeastRecentlyUsedTrees(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Gograph Test", "-c", "user.email=gograph-test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("go.mod", "module example.com/revcap\n\ngo 1.22\n")
	var commits []string
	for _, body := range []string{"1", "2", "3"} {
		write("app/a.go", "package app\n\nfunc V() int { return "+body+" }\n")
		git("add", "-A")
		git("commit", "-qm", "c"+body)
		commits = append(commits, git("rev-parse", "HEAD"))
	}
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatalf("build: %s", stderr)
	}
	cache := filepath.Join(root, ".gograph", "revs")
	// Read commit 0, then 1; measure one tree to size the cap for two trees.
	for _, commit := range commits[:2] {
		if _, stderr, code := run("--rev", commit, "source", "V"); code != 0 {
			t.Fatalf("--rev %s: %s", commit, stderr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	one := revisionTreeSize(cache, commits[0], false)
	if one <= 0 {
		t.Fatalf("tree size must be recorded: %d", one)
	}
	t.Setenv(revisionCacheMaxEnv, strconv.FormatInt(one*2+one/2, 10))
	// Touch commit 0 so commit 1 is the least recently used.
	if _, _, code := run("--rev", commits[0], "source", "V"); code != 0 {
		t.Fatal("reuse commit 0")
	}
	time.Sleep(20 * time.Millisecond)
	releaseHeldRevisionLocks() // each CLI command is its own process
	_, stderr, code := run("--rev", commits[2], "source", "V")
	if code != 0 || !strings.Contains(stderr, "removed the least recently used revision tree "+commits[1]) {
		t.Fatalf("a third tree over the cap evicts the LRU one: code=%d err=%s", code, stderr)
	}
	for commit, want := range map[string]bool{commits[0]: true, commits[1]: false, commits[2]: true} {
		_, err := os.Stat(filepath.Join(cache, commit))
		if (err == nil) != want {
			t.Errorf("tree %s present=%v, want %v", commit, err == nil, want)
		}
	}
}

func TestRevisionTreesAreSharedByWorktreesAndInUseTreesAreNotEvicted(t *testing.T) {
	base := t.TempDir()
	t.Setenv(revisionDirEnv, filepath.Join(base, "revs"))
	root := filepath.Join(base, "repo")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Gograph Test", "-c", "user.email=gograph-test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(root, "init", "-q")
	var commits []string
	for _, body := range []string{"1", "2"} {
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/shared\n\ngo 1.22\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "app", "a.go"), []byte("package app\n\nfunc V() int { return "+body+" }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(root, "add", "-A")
		git(root, "commit", "-qm", "c"+body)
		commits = append(commits, git(root, "rev-parse", "HEAD"))
	}
	worktree := filepath.Join(base, "wt")
	git(root, "worktree", "add", "-q", "--detach", worktree, "HEAD")
	runIn := func(dir string, args ...string) (string, string, int) {
		return runCLIParityInDir(t, dir, func() int { return Run(args) })
	}
	for _, dir := range []string{root, worktree} {
		if _, stderr, code := runIn(dir, "build", "."); code != 0 {
			t.Fatalf("build %s: %s", dir, stderr)
		}
	}
	if out, stderr, code := runIn(root, "--rev", commits[0], "source", "V"); code != 0 || !strings.Contains(out, "return 1") {
		t.Fatalf("--rev in the main checkout: code=%d out=%s err=%s", code, out, stderr)
	}
	trees, _ := filepath.Glob(filepath.Join(base, "revs", "*", commits[0]))
	if len(trees) != 1 {
		t.Fatalf("one shared tree for the commit: %v", trees)
	}
	marker := filepath.Join(trees[0], "reused-marker")
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, stderr, code := runIn(worktree, "--rev", commits[0], "source", "V"); code != 0 || !strings.Contains(out, "return 1") {
		t.Fatalf("--rev in the worktree: code=%d out=%s err=%s", code, out, stderr)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the worktree must reuse the shared tree, not extract its own")
	}
	if _, err := os.Stat(filepath.Join(worktree, ".gograph", "revs")); err == nil {
		t.Fatal("no per-checkout revs directory in shared mode")
	}

	// A tree that another process reads (shared lock held) is never evicted.
	cacheRoot := filepath.Dir(trees[0])
	reader := flock.New(filepath.Join(cacheRoot, commits[0]+revisionLockSuffix))
	if locked, err := reader.TryRLock(); err != nil || !locked {
		t.Fatalf("reader lock: %v %v", locked, err)
	}
	t.Setenv(revisionCacheMaxEnv, "1")
	releaseHeldRevisionLocks()
	if _, stderr, code := runIn(root, "--rev", commits[1], "source", "V"); code != 0 {
		t.Fatalf("--rev second commit: %s", stderr)
	}
	if _, err := os.Stat(trees[0]); err != nil {
		t.Fatal("a tree held by a reader must survive eviction")
	}
	_ = reader.Unlock()
	if _, stderr, code := runIn(root, "--rev", "HEAD~1", "source", "V"); code != 0 {
		t.Fatalf("--rev again: %s", stderr)
	}
}

// releaseHeldRevisionLocks drops this test process's shared tree locks, as
// exiting a CLI command does.
func releaseHeldRevisionLocks() {
	heldRevisionLocksMu.Lock()
	defer heldRevisionLocksMu.Unlock()
	for path, lock := range heldRevisionLocks {
		_ = lock.Unlock()
		delete(heldRevisionLocks, path)
	}
}

func TestSharedRevisionTreesRemoveThePerCheckoutCache(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Gograph Test", "-c", "user.email=gograph-test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	for _, body := range []string{"1", "2"} {
		_ = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/legacy\n\ngo 1.22\n"), 0o644)
		_ = os.WriteFile(filepath.Join(root, "app", "a.go"), []byte("package app\n\nfunc V() int { return "+body+" }\n"), 0o644)
		git("add", "-A")
		git("commit", "-qm", "c"+body)
	}
	run := func(args ...string) (string, string, int) {
		return runCLIParityInDir(t, root, func() int { return Run(args) })
	}
	if _, stderr, code := run("build", "."); code != 0 {
		t.Fatal(stderr)
	}
	// Fill the per-checkout cache as earlier versions did.
	if _, stderr, code := run("--rev", "HEAD~1", "source", "V"); code != 0 {
		t.Fatal(stderr)
	}
	legacy := filepath.Join(root, ".gograph", "revs")
	if trees, _ := filepath.Glob(filepath.Join(legacy, "*")); len(trees) == 0 {
		t.Fatal("per-checkout tree expected with GOGRAPH_REVS_DIR=off")
	}
	releaseHeldRevisionLocks()
	t.Setenv(revisionDirEnv, filepath.Join(base, "shared"))
	_, stderr, code := run("--rev", "HEAD~1", "source", "V")
	if code != 0 || !strings.Contains(stderr, "of per-checkout revision trees") {
		t.Fatalf("shared mode removes the per-checkout trees: code=%d err=%s", code, stderr)
	}
	if dirs, _ := filepath.Glob(filepath.Join(legacy, "*")); func() bool {
		for _, d := range dirs {
			if info, err := os.Stat(d); err == nil && info.IsDir() {
				return true
			}
		}
		return false
	}() {
		t.Fatalf("no per-checkout tree may remain: %v", dirs)
	}
}
