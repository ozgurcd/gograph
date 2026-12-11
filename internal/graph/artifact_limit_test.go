package graph

import (
	"os"
	"testing"
)

func TestParseArtifactByteLimit(t *testing.T) {
	tests := map[string]int64{
		"1GiB":    1 << 30,
		"1536MiB": 1536 << 20,
		"2GB":     2_000_000_000,
		"1048576": 1 << 20,
		"8GiB":    8 << 30,
	}
	for input, want := range tests {
		got, err := ParseArtifactByteLimit(input)
		if err != nil {
			t.Fatalf("ParseArtifactByteLimit(%q): %v", input, err)
		}
		if got != want {
			t.Errorf("ParseArtifactByteLimit(%q) = %d, want %d", input, got, want)
		}
	}
	for _, input := range []string{"", "0", "512KiB", "9GiB", "1TiB", "nope", "1.5GiB"} {
		if _, err := ParseArtifactByteLimit(input); err == nil {
			t.Errorf("ParseArtifactByteLimit(%q) unexpectedly succeeded", input)
		}
	}
}

func TestFormatArtifactBytes(t *testing.T) {
	if got := FormatArtifactBytes(DefaultMaxArtifactBytes); got != "1 GiB" {
		t.Fatalf("default phrase = %q, want 1 GiB", got)
	}
	if got := FormatArtifactBytes(512 << 20); got != "512 MiB" {
		t.Fatalf("512 MiB phrase = %q", got)
	}
}

func TestUnsetArtifactLimitKeepsDefault(t *testing.T) {
	if os.Getenv(EnvMaxArtifactBytes) != "" {
		t.Skip("operator override is set")
	}
	if ArtifactLimitError() != nil {
		t.Fatal(ArtifactLimitError())
	}
	if MaxArtifactBytes != DefaultMaxArtifactBytes {
		t.Fatalf("MaxArtifactBytes = %d, want %d", MaxArtifactBytes, DefaultMaxArtifactBytes)
	}
}
