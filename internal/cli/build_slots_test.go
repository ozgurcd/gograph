package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// useBuildSlots gives a test its own slots.
func useBuildSlots(t *testing.T, dir, limit string) {
	t.Helper()
	previous := buildSlotDir
	buildSlotDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { buildSlotDir = previous })
	t.Setenv(maxBuildsEnv, limit)
}

func TestBuildSlotsLimitSimultaneousAnalyses(t *testing.T) {
	useBuildSlots(t, t.TempDir(), "2")
	var running, most atomic.Int32
	done := make(chan error)
	for range 6 {
		go func() {
			release, err := acquireBuildSlot(context.Background())
			if err == nil {
				now := running.Add(1)
				for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
				}
				time.Sleep(20 * time.Millisecond)
				running.Add(-1)
				release()
			}
			done <- err
		}()
	}
	for range 6 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got := most.Load(); got != 2 {
		t.Fatalf("%d analyses ran at a time, want 2", got)
	}
}

func TestBuildSlotWaitEndsWithItsContextAndItsLimit(t *testing.T) {
	useBuildSlots(t, t.TempDir(), "1")
	release, err := acquireBuildSlot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := acquireBuildSlot(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled wait returned %v", err)
	}
	// Without a free slot the analysis starts anyway after the wait limit.
	for _, wait := range []string{"30ms", "0"} {
		t.Setenv(buildWaitEnv, wait)
		extra, err := acquireBuildSlot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		extra()
	}
	release()
}

func TestBuildSlotLimitCanBeRemoved(t *testing.T) {
	useBuildSlots(t, t.TempDir(), "0")
	for range 5 {
		if _, err := acquireBuildSlot(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(maxBuildsEnv, "many")
	if got := maxBuilds(); got != defaultMaxBuilds {
		t.Fatalf("invalid limit gives %d, want the default", got)
	}
}

func TestBuildSlotOfAKilledProcessIsFree(t *testing.T) {
	const helper = "GOGRAPH_TEST_SLOT_HOLDER"
	if dir := os.Getenv(helper); dir != "" {
		useBuildSlots(t, dir, "1")
		if _, err := acquireBuildSlot(context.Background()); err != nil {
			t.Fatal(err)
		}
		_, _ = os.Stdout.WriteString("held\n")
		time.Sleep(time.Minute)
		return
	}
	dir := t.TempDir()
	useBuildSlots(t, dir, "1")
	holder := exec.Command(os.Args[0], "-test.run=^TestBuildSlotOfAKilledProcessIsFree$")
	holder.Env = append(os.Environ(), helper+"="+dir)
	out, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := acquireBuildSlot(ctx); err == nil {
		t.Fatal("the slot of a running process was free")
	}
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait()
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	release, err := acquireBuildSlot(ctx)
	if err != nil {
		t.Fatalf("the slot of a killed process stayed taken: %v", err)
	}
	release()
}
