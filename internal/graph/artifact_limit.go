package graph

import (
	"fmt"
	"os"

	"github.com/ozgurcd/gograph/internal/memorylimit"
)

// EnvMaxArtifactBytes overrides the whole-artifact JSON ceiling for this
// process. It accepts the same sizes as --max-memory, for example 1536MiB,
// 2GiB, or a raw byte count. It is not the soft Go runtime target set by
// --max-memory.
const EnvMaxArtifactBytes = "GOGRAPH_MAX_ARTIFACT_BYTES"

// DefaultMaxArtifactBytes is the ceiling when EnvMaxArtifactBytes is unset.
const DefaultMaxArtifactBytes int64 = 1 << 30

const (
	minArtifactBytes        int64 = 1 << 20
	maxArtifactBytesCeiling int64 = 8 << 30
)

// MaxArtifactBytes is the process ceiling for whole-artifact JSON reads and
// writes. Repository graphs are in-memory query artifacts; an unbounded file
// could exhaust the process before a recovery build starts. Builds treat an
// oversized previous graph as unusable and reconstruct it from source.
var MaxArtifactBytes = DefaultMaxArtifactBytes

var artifactLimitErr error

func init() {
	raw := os.Getenv(EnvMaxArtifactBytes)
	if raw == "" {
		return
	}
	limit, err := ParseArtifactByteLimit(raw)
	if err != nil {
		artifactLimitErr = fmt.Errorf("%s: %w", EnvMaxArtifactBytes, err)
		return
	}
	MaxArtifactBytes = limit
}

// ArtifactLimitError reports an invalid EnvMaxArtifactBytes value. An empty
// variable is not an error. Callers that start a process must refuse to run
// when this is non-nil so a typo cannot silently keep the default ceiling.
func ArtifactLimitError() error {
	return artifactLimitErr
}

// ParseArtifactByteLimit parses one size and rejects values outside the
// supported ceiling range. The range stays finite so the safety bound cannot
// be removed.
func ParseArtifactByteLimit(value string) (int64, error) {
	limit, err := memorylimit.ParseSize(value)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %w", value, err)
	}
	if limit < minArtifactBytes || limit > maxArtifactBytesCeiling {
		return 0, fmt.Errorf("size %q is %s, want %s to %s", value, FormatArtifactBytes(limit), FormatArtifactBytes(minArtifactBytes), FormatArtifactBytes(maxArtifactBytesCeiling))
	}
	return limit, nil
}

// ArtifactLimitPhrase renders the effective ceiling, for example "1 GiB".
func ArtifactLimitPhrase() string {
	return FormatArtifactBytes(MaxArtifactBytes)
}

// FormatArtifactBytes renders a byte count with a binary unit when the count
// is an exact multiple of that unit.
func FormatArtifactBytes(bytes int64) string {
	switch {
	case bytes >= 1<<30 && bytes%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", bytes>>30)
	case bytes >= 1<<20 && bytes%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", bytes>>20)
	case bytes >= 1<<10 && bytes%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", bytes>>10)
	default:
		return fmt.Sprintf("%d bytes", bytes)
	}
}
