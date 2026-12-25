package memorylimit

import (
	"math"
	"runtime"
	"runtime/debug"
	"testing"
)

func TestParseSize(t *testing.T) {
	tests := map[string]int64{
		"1GiB":   1 << 30,
		"1Gb":    1_000_000_000,
		"512MiB": 512 << 20,
		"64mb":   64_000_000,
		"4096":   4096,
	}
	for input, want := range tests {
		got, err := ParseSize(input)
		if err != nil {
			t.Fatalf("ParseSize(%q): %v", input, err)
		}
		if got != want {
			t.Errorf("ParseSize(%q) = %d, want %d", input, got, want)
		}
	}
	for _, input := range []string{"", "0", "1.5GiB", "GiB", "1XB", "999999999999999999999GiB"} {
		if _, err := ParseSize(input); err == nil {
			t.Errorf("ParseSize(%q) unexpectedly succeeded", input)
		}
	}
}

func TestPolicyValidation(t *testing.T) {
	if err := (Policy{Mode: ModeLow, MaxBytes: 1 << 30}).Validate(); err != nil {
		t.Fatalf("valid low-memory policy: %v", err)
	}
	if err := (Policy{Mode: ModeStandard, MaxBytes: 1 << 30}).Validate(); err == nil {
		t.Fatal("standard mode unexpectedly accepted --max-memory")
	}
	if mode, err := ParseMode("normal"); err != nil || mode != ModeStandard {
		t.Fatalf("ParseMode(normal) = %q, %v", mode, err)
	}
}

func TestApplyPreservesStricterExistingLimitAndRestores(t *testing.T) {
	const existing = int64(256 << 20)
	prior := debug.SetMemoryLimit(existing)
	t.Cleanup(func() { debug.SetMemoryLimit(prior) })

	controller, err := Apply(Policy{Mode: ModeLow, MaxBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if got := controller.EffectiveLimit(); got != existing {
		t.Fatalf("effective limit = %d, want preserved %d", got, existing)
	}
	controller.Restore()
	if got := debug.SetMemoryLimit(math.MaxInt64); got != existing {
		t.Fatalf("restored limit = %d, want %d", got, existing)
	}
	debug.SetMemoryLimit(existing)
}

func TestModesHaveOneNameForUsersAndKeepTheOldOnes(t *testing.T) {
	for value, want := range map[string]Mode{
		"speed": ModeSpeed, "balanced": ModeStandard, "memory": ModeLow,
		"standard": ModeStandard, "normal": ModeStandard, "low": ModeLow, " Memory ": ModeLow,
	} {
		if got, err := ParseMode(value); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", value, got, err, want)
		}
	}
	if _, err := ParseMode("fast"); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

func currentGCPercent() int {
	percent := debug.SetGCPercent(100)
	debug.SetGCPercent(percent)
	return percent
}

func TestNestedPoliciesReplaceAndRestoreEachOther(t *testing.T) {
	t.Setenv("GOGC", "")
	priorGC, priorLimit := debug.SetGCPercent(100), debug.SetMemoryLimit(-1)
	t.Cleanup(func() {
		debug.SetGCPercent(priorGC)
		debug.SetMemoryLimit(priorLimit)
	})
	outer, err := Apply(Policy{Mode: ModeSpeed})
	if err != nil {
		t.Fatal(err)
	}
	if got := currentGCPercent(); got != speedGCPercent {
		t.Fatalf("speed mode collects at %d%%, want %d%%", got, speedGCPercent)
	}
	inner, err := Apply(Policy{Mode: ModeLow, MaxBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	// Collections go on adjusting the inner policy, never the outer one.
	for range 3 {
		runtime.GC()
	}
	if got := currentGCPercent(); got > int(lowCollection.maxPercent) {
		t.Fatalf("low mode collects at %d%%, want at most %d%%", got, lowCollection.maxPercent)
	}
	if got := debug.SetMemoryLimit(-1); got > 1<<30 {
		t.Fatalf("low mode has the limit %d, want at most the requested one", got)
	}
	inner.Restore()
	inner.Restore()
	if got := currentGCPercent(); got != speedGCPercent {
		t.Fatalf("the outer policy came back with %d%%, want %d%%", got, speedGCPercent)
	}
	if got := debug.SetMemoryLimit(-1); got != priorLimit {
		t.Fatalf("the outer policy came back with the limit %d, want %d", got, priorLimit)
	}
	outer.Restore()
	if got := currentGCPercent(); got != 100 {
		t.Fatalf("the process was left with %d%%, want 100%%", got)
	}
}

func TestCollectionPercentShrinksWithTheHeap(t *testing.T) {
	for _, test := range []struct {
		limits collection
		live   uint64
		want   int
	}{
		{lowCollection, 0, 25}, {lowCollection, 1 << 30, 9}, {lowCollection, 8 << 30, 6},
		{standardCollection, 100 << 20, 100}, {standardCollection, 512 << 20, 50}, {standardCollection, 8 << 30, 25},
		{queryCollection, 320 << 20, 22},
	} {
		if got := test.limits.percent(test.live); got != test.want {
			t.Errorf("%d MiB live: %d%%, want %d%%", test.live>>20, got, test.want)
		}
	}
}

func TestAUsersCollectionPercentIsKept(t *testing.T) {
	t.Setenv("GOGC", "40")
	prior := debug.SetGCPercent(40)
	t.Cleanup(func() { debug.SetGCPercent(prior) })
	for _, mode := range []Mode{ModeSpeed, ModeStandard} {
		controller, err := Apply(Policy{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		if got := currentGCPercent(); got != 40 {
			t.Errorf("%s mode changed the user's 40%% to %d%%", mode, got)
		}
		controller.Restore()
	}
}
