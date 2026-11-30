package releasenotes

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ozgurcd/gograph"
)

const notes = `# Release Notes

## Unreleased

- new thing

## v1.2.3 — 2026-01-03

Third.

## v1.2.2 - 2026-01-02

Second.

## v1.2.1 — 2026-01-01

First.
`

func versions(report Report) []string {
	out := []string{}
	for _, section := range report.Sections {
		out = append(out, section.Version)
	}
	return out
}

func TestParseAndSelect(t *testing.T) {
	sections := Parse(notes)
	if got := versions(Report{Sections: sections}); !reflect.DeepEqual(got, []string{"Unreleased", "v1.2.3", "v1.2.2", "v1.2.1"}) {
		t.Fatalf("parsed %v", got)
	}
	if sections[2].Date != "2026-01-02" || sections[2].Body != "Second." {
		t.Fatalf("section = %+v", sections[2])
	}
	for name, testCase := range map[string]struct {
		running, since string
		want           []string
	}{
		"release":               {"1.2.2", "", []string{"v1.2.2"}},
		"release with v prefix": {"v1.2.3", "", []string{"v1.2.3"}},
		"development build":     {"dev+abc.dirty", "", []string{"Unreleased", "v1.2.3"}},
		"branch pseudo-version": {"1.2.4-0.20260105-abcdef", "", []string{"Unreleased", "v1.2.3"}},
		"since on a release":    {"1.2.3", "v1.2.1", []string{"v1.2.3", "v1.2.2"}},
		"since on a dev build":  {"dev", "1.2.2", []string{"Unreleased", "v1.2.3"}},
		"unknown release":       {"1.9.0", "", []string{}},
	} {
		if got := versions(Select(sections, testCase.running, testCase.since)); !reflect.DeepEqual(got, testCase.want) {
			t.Errorf("%s: got %v, want %v", name, got, testCase.want)
		}
	}
	if report := Select(sections, "1.9.0", ""); !strings.Contains(report.Note, "1.9.0") {
		t.Errorf("missing note for unknown release: %+v", report)
	}
	if report := Select(sections, "1.2.3", "latest"); report.Note == "" {
		t.Error("invalid --since accepted")
	}
}

func TestEmbeddedReleaseNotesParse(t *testing.T) {
	sections := Parse(gograph.ReleaseNotes)
	if len(sections) < 10 || canonical(sections[len(sections)-1].Version) == "" {
		t.Fatalf("embedded release notes parsed into %d sections", len(sections))
	}
}

func TestEmbeddedReleaseNotesCoverCurrentVersion(t *testing.T) {
	rawConfig, err := os.ReadFile("../../.bumpversion.cfg")
	if err != nil {
		t.Fatalf("read .bumpversion.cfg: %v", err)
	}
	var currentVersion string
	for line := range strings.SplitSeq(string(rawConfig), "\n") {
		trimmed := strings.TrimSpace(line)
		if key, value, found := strings.Cut(trimmed, "="); found && strings.TrimSpace(key) == "current_version" {
			currentVersion = strings.TrimSpace(value)
			break
		}
	}
	if currentVersion == "" {
		t.Fatal(".bumpversion.cfg is missing current_version")
	}

	sections := Parse(gograph.ReleaseNotes)
	if len(sections) == 0 {
		t.Fatal("embedded RELEASE_NOTES.md parsed into 0 sections")
	}

	unreleasedIndices := []int{}
	var currentSection *Section
	wantVersion := "v" + currentVersion
	for index := range sections {
		if sections[index].Version == "Unreleased" {
			unreleasedIndices = append(unreleasedIndices, index)
		}
		if sections[index].Version == wantVersion && currentSection == nil {
			currentSection = &sections[index]
		}
	}

	if len(unreleasedIndices) > 1 {
		t.Fatalf("RELEASE_NOTES.md has multiple ## Unreleased sections at indices %v", unreleasedIndices)
	}
	if len(unreleasedIndices) == 1 {
		if unreleasedIndices[0] != 0 {
			t.Fatalf("## Unreleased must appear at index 0, found at index %d", unreleasedIndices[0])
		}
		if strings.TrimSpace(sections[0].Body) == "" {
			t.Fatal("## Unreleased section has an empty body")
		}
	}

	if currentSection == nil {
		t.Fatalf("RELEASE_NOTES.md is missing section %s for current_version=%s", wantVersion, currentVersion)
	}
	parsedDate, err := time.Parse("2006-01-02", currentSection.Date)
	if len(currentSection.Date) != len("2006-01-02") || err != nil || parsedDate.Format("2006-01-02") != currentSection.Date {
		t.Fatalf("RELEASE_NOTES.md section %s has invalid date %q (want YYYY-MM-DD)", wantVersion, currentSection.Date)
	}
	if strings.TrimSpace(currentSection.Body) == "" {
		t.Fatalf("RELEASE_NOTES.md section %s has an empty body", wantVersion)
	}
}
