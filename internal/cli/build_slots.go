package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const (
	// maxBuildsEnv overrides defaultMaxBuilds; 0 removes the limit.
	maxBuildsEnv = "GOGRAPH_MAX_BUILDS"
	// defaultMaxBuilds is the number of type-checked analyses that may run at
	// a time on this machine, over all checkouts and processes of the user.
	// Each uses every processor and up to a few gigabytes, so more at a time
	// finish no sooner and can exhaust the memory.
	defaultMaxBuilds = 2
	// slotMinFiles is the number of source files from which an analysis takes
	// a slot. Smaller ones need a second and little memory, and should not
	// wait for a large one.
	slotMinFiles = 300
	// maxBuildsLimit bounds what maxBuildsEnv may ask for.
	maxBuildsLimit = 64
)

func maxBuilds() int {
	limit, err := strconv.Atoi(strings.TrimSpace(os.Getenv(maxBuildsEnv)))
	if err != nil || limit < 0 {
		return defaultMaxBuilds
	}
	return min(limit, maxBuildsLimit)
}

// buildSlotDir returns the directory of the slot locks.
var buildSlotDir = func() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "gograph", "builds"), nil
}

// acquireBuildSlot waits until fewer than maxBuilds type-checked analyses run
// on this machine. The limit protects the machine, not the result: when it
// cannot be enforced, or no slot is free within the build wait limit, the
// analysis runs all the same. The operating system frees the slot of a process
// that dies. A caller must not take another gograph lock while it holds a
// slot; only then can no two builds wait for each other.
func acquireBuildSlot(ctx context.Context) (release func(), err error) {
	free := func() {}
	limit := maxBuilds()
	if limit == 0 {
		return free, ctx.Err()
	}
	dir, err := buildSlotDir()
	if err != nil || os.MkdirAll(dir, 0o700) != nil {
		return free, ctx.Err()
	}
	try := func() (locked, usable bool) {
		for slot := 1; slot <= limit; slot++ {
			lock := flock.New(filepath.Join(dir, fmt.Sprintf("slot-%d.lock", slot)), flock.SetPermissions(0o600))
			ok, err := lock.TryLock()
			if ok {
				free = func() { _ = lock.Unlock() }
				return true, true
			}
			usable = usable || err == nil
		}
		return false, usable
	}
	locked, usable := try()
	wait := buildWaitLimit()
	if locked || !usable || wait == 0 {
		return free, ctx.Err()
	}
	message := fmt.Sprintf("gograph build: waiting up to %s for another large analysis on this machine to finish: at most %d run at a time (%s changes that)", wait, limit, maxBuildsEnv)
	locked, _ = waitForLock(wait, message, func(waiting context.Context, poll time.Duration) (bool, error) {
		ticker := time.NewTicker(poll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-waiting.Done():
				return false, waiting.Err()
			case <-ticker.C:
				if locked, _ := try(); locked {
					return true, nil
				}
			}
		}
	})
	if err := ctx.Err(); err != nil {
		free()
		return func() {}, err
	}
	if !locked {
		fmt.Fprintln(os.Stderr, "gograph build: no other analysis finished in time; starting this one as well")
	}
	return free, nil
}
