// Package memorylimit configures the Go runtime for memory-conscious analysis.
package memorylimit

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
)

// Mode selects what a run spends least of: time or memory. It never changes
// an answer.
type Mode string

const (
	ModeSpeed    Mode = "speed"
	ModeStandard Mode = "standard" // "balanced" to users
	ModeLow      Mode = "low"      // "memory" to users
)

// collection says how far the heap may grow before the garbage collector runs
// again: by headroom, within these percentages. A fixed percentage would waste
// the most memory where a run already needs the most.
type collection struct {
	headroom               uint64
	minPercent, maxPercent uint64
}

var (
	lowCollection      = collection{headroom: 100 << 20, minPercent: 6, maxPercent: 25}
	standardCollection = collection{headroom: 256 << 20, minPercent: 25, maxPercent: 100}
	// A query allocates far less than a build, so collecting more often costs
	// it little.
	queryCollection = collection{headroom: 72 << 20, minPercent: 15, maxPercent: 100}
)

const (
	speedGCPercent = 200
	// lowMemorySlack is the freed memory a build may keep.
	lowMemorySlack = 24 << 20
)

// lowMemoryFloor keeps small builds from collecting garbage all the time.
const lowMemoryFloor = 128 << 20

// Policy is an operational resource policy. MaxBytes is a soft Go-runtime
// memory target, not an RSS limit or a hard allocation cap.
type Policy struct {
	Mode     Mode
	MaxBytes int64
	// Query says that the run only answers questions about a stored graph.
	Query bool
}

// Standard returns the default policy used when no memory flags are supplied.
func Standard() Policy {
	return Policy{Mode: ModeStandard}
}

// Validate checks the relationship between the selected mode and limit.
func (p Policy) Validate() error {
	switch p.Mode {
	case ModeSpeed, ModeStandard, ModeLow:
	default:
		return modeError(string(p.Mode))
	}
	if p.MaxBytes < 0 {
		return fmt.Errorf("maximum memory must be positive")
	}
	if p.MaxBytes > 0 && p.Mode != ModeLow {
		return fmt.Errorf("--max-memory requires --optimize=memory (or --memory-mode=low)")
	}
	return nil
}

// ParseMode accepts speed, balanced and memory, and the older names of the
// last two: standard or normal, and low.
func ParseMode(value string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "speed":
		return ModeSpeed, nil
	case "balanced", "standard", "normal":
		return ModeStandard, nil
	case "memory", "low":
		return ModeLow, nil
	default:
		return "", modeError(value)
	}
}

func modeError(value string) error {
	return fmt.Errorf("want speed, balanced or memory (or the older names standard and low), got %q", value)
}

// ParseSize parses an integer byte count with decimal (KB/MB/GB/TB) or binary
// (KiB/MiB/GiB/TiB) units. Unit matching is case-insensitive.
func ParseSize(value string) (int64, error) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return 0, fmt.Errorf("memory size is empty")
	}
	digitEnd := 0
	for digitEnd < len(raw) && raw[digitEnd] >= '0' && raw[digitEnd] <= '9' {
		digitEnd++
	}
	if digitEnd == 0 {
		return 0, fmt.Errorf("invalid memory size %q", value)
	}
	number, err := strconv.ParseUint(raw[:digitEnd], 10, 64)
	if err != nil || number == 0 {
		return 0, fmt.Errorf("memory size must be a positive integer, got %q", value)
	}
	unit := strings.ToLower(strings.TrimSpace(raw[digitEnd:]))
	multipliers := map[string]uint64{
		"": 1, "b": 1,
		"k": 1_000, "kb": 1_000, "ki": 1 << 10, "kib": 1 << 10,
		"m": 1_000_000, "mb": 1_000_000, "mi": 1 << 20, "mib": 1 << 20,
		"g": 1_000_000_000, "gb": 1_000_000_000, "gi": 1 << 30, "gib": 1 << 30,
		"t": 1_000_000_000_000, "tb": 1_000_000_000_000, "ti": 1 << 40, "tib": 1 << 40,
	}
	multiplier, ok := multipliers[unit]
	if !ok {
		return 0, fmt.Errorf("unsupported memory unit in %q", value)
	}
	if number > math.MaxInt64/multiplier {
		return 0, fmt.Errorf("memory size %q exceeds the supported range", value)
	}
	return int64(number * multiplier), nil
}

// FormatSize renders a byte count with an exact binary unit when possible.
func FormatSize(bytes int64) string {
	for _, unit := range []struct {
		name  string
		bytes int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
		if bytes >= unit.bytes && bytes%unit.bytes == 0 {
			return fmt.Sprintf("%d%s", bytes/unit.bytes, unit.name)
		}
	}
	return fmt.Sprintf("%dB", bytes)
}

// Controller owns a temporary process-wide runtime policy.
type Controller struct {
	policy         Policy
	effectiveLimit int64
	userLimit      int64       // the limit the process started with
	userGC         int         // the percentage the process started with
	outer          *Controller // in effect again after Restore
	adjusting      bool        // a cleanup will call adjustAfterCollection
}

// The runtime settings belong to the process, so one controller has them at a
// time.
var (
	inEffectMu sync.Mutex
	inEffect   *Controller
)

// Apply activates a validated policy in place of the one in effect. An
// existing stricter GOMEMLIMIT is preserved rather than silently relaxed, and
// so is a GOGC the user has set.
func Apply(policy Policy) (*Controller, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	inEffectMu.Lock()
	defer inEffectMu.Unlock()
	c := &Controller{policy: policy, outer: inEffect}
	if c.outer != nil {
		c.userLimit, c.userGC = c.outer.userLimit, c.outer.userGC
	} else {
		c.userLimit = debug.SetMemoryLimit(-1)
		c.userGC = debug.SetGCPercent(100)
	}
	c.effectiveLimit = c.userLimit
	if policy.MaxBytes > 0 && policy.MaxBytes < c.effectiveLimit {
		c.effectiveLimit = policy.MaxBytes
	}
	inEffect = c
	c.enforce()
	return c, nil
}

// enforce sets the runtime for c. The caller holds inEffectMu.
func (c *Controller) enforce() {
	debug.SetMemoryLimit(c.effectiveLimit)
	keepsUserGC := os.Getenv("GOGC") != ""
	if c.policy.Mode == ModeLow {
		keepsUserGC = c.userGC >= 0 && c.userGC < int(lowCollection.maxPercent)
	}
	switch {
	case keepsUserGC:
		debug.SetGCPercent(c.userGC)
	case c.policy.Mode == ModeSpeed:
		debug.SetGCPercent(speedGCPercent)
	default:
		c.adjust()
	}
}

// adjustAfterCollection sets the percentage that fits the live heap after
// every garbage collection, while the policy is in effect. The cleanup of an
// unreachable object tells when a collection has run.
func (c *Controller) adjustAfterCollection() {
	inEffectMu.Lock()
	defer inEffectMu.Unlock()
	c.adjusting = false
	if inEffect == c {
		c.adjust()
	}
}

func (c *Controller) adjust() {
	limits := standardCollection
	switch {
	case c.policy.Mode == ModeLow:
		limits = lowCollection
	case c.policy.Query:
		limits = queryCollection
	}
	usage := []metrics.Sample{
		{Name: "/gc/heap/live:bytes"}, {Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/heap/free:bytes"},
	}
	metrics.Read(usage)
	for _, sample := range usage {
		if sample.Value.Kind() != metrics.KindUint64 {
			debug.SetGCPercent(int(limits.maxPercent))
			return
		}
	}
	live := usage[0].Value.Uint64()
	percent := limits.percent(live)
	debug.SetGCPercent(percent)
	if !c.adjusting {
		c.adjusting = true
		marker := new([16]byte)
		runtime.AddCleanup(marker, (*Controller).adjustAfterCollection, c)
	}
	if c.policy.Mode != ModeLow {
		return
	}
	// Close to its limit the runtime returns freed memory at once instead of
	// a while later. The limit covers what the heap may grow to and everything
	// that is not free memory: with less, collections would never stop.
	other := usage[1].Value.Uint64() - usage[2].Value.Uint64() - usage[3].Value.Uint64() - usage[4].Value.Uint64()
	target := int64(live + live*uint64(percent)/100 + other + lowMemorySlack)
	debug.SetMemoryLimit(min(c.effectiveLimit, max(target, lowMemoryFloor)))
}

func (l collection) percent(live uint64) int {
	return int(min(l.maxPercent, max(l.minPercent, 100*l.headroom/max(live, 1))))
}

// Policy returns the requested policy.
func (c *Controller) Policy() Policy {
	if c == nil {
		return Standard()
	}
	return c.policy
}

// EffectiveLimit returns the applied Go-runtime memory target. MaxInt64 means
// that neither the command nor the existing environment supplied a limit.
func (c *Controller) EffectiveLimit() int64 {
	if c == nil {
		return math.MaxInt64
	}
	return c.effectiveLimit
}

// BoundedEffectiveLimit returns zero when no finite runtime limit is active.
func (c *Controller) BoundedEffectiveLimit() int64 {
	limit := c.EffectiveLimit()
	if limit == math.MaxInt64 {
		return 0
	}
	return limit
}

// Reclaim forces a GC and returns unused pages to the operating system in low
// mode. It is intended for phase boundaries where large analysis structures
// are no longer reachable.
func (c *Controller) Reclaim() {
	if c != nil && c.policy.Mode == ModeLow {
		debug.FreeOSMemory()
	}
}

// Restore puts the policy that Apply replaced back into effect, or the
// settings the process started with. A second call does nothing.
func (c *Controller) Restore() {
	if c == nil {
		return
	}
	inEffectMu.Lock()
	defer inEffectMu.Unlock()
	if inEffect != c {
		return
	}
	inEffect = c.outer
	if inEffect != nil {
		inEffect.enforce()
		return
	}
	debug.SetGCPercent(c.userGC)
	debug.SetMemoryLimit(c.userLimit)
}
