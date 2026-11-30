package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ozgurcd/gograph/internal/mcpbundle"
	"github.com/ozgurcd/gograph/internal/releasenotes"
)

const releaseDateLayout = "2006-01-02"

var unreleasedHeadingLine = regexp.MustCompile(`^## Unreleased\b(?:\s*[—-]+\s*.*)?$`)

type prepareOptions struct {
	repositoryRoot string
	bump           string
	date           string
}

type prepareDependencies struct {
	stdout io.Writer
	build  func(context.Context, string, string, string) ([]mcpbundle.Artifact, error)
	render func(string, []mcpbundle.Artifact) ([]byte, error)
	verify func(string, string, string) error
	smoke  func(context.Context, string, string) error
}

func defaultPrepareDependencies() prepareDependencies {
	return prepareDependencies{
		stdout: os.Stdout,
		build:  mcpbundle.BuildAll,
		render: renderServerDocument,
		verify: verifyInputs,
		smoke: func(ctx context.Context, version, input string) error {
			return runSmoke(ctx, []string{"--version", version, "--input", input})
		},
	}
}

func runPrepare(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("prepare", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repositoryRoot := fs.String("repository-root", ".", "gograph repository root")
	bump := fs.String("bump", "patch", "version bump kind: patch, minor, or major")
	date := fs.String("date", time.Now().UTC().Format(releaseDateLayout), "release date in YYYY-MM-DD format")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("prepare accepts no positional arguments")
	}
	return runPrepareWithDependencies(ctx, prepareOptions{
		repositoryRoot: *repositoryRoot,
		bump:           *bump,
		date:           *date,
	}, defaultPrepareDependencies())
}

func runPrepareWithDependencies(ctx context.Context, options prepareOptions, dependencies prepareDependencies) (resultErr error) {
	if dependencies.stdout == nil || dependencies.build == nil || dependencies.render == nil || dependencies.verify == nil || dependencies.smoke == nil {
		return errors.New("prepare dependencies are incomplete")
	}
	if !isValidReleaseDate(options.date) {
		return fmt.Errorf("invalid release date %q (want YYYY-MM-DD)", options.date)
	}
	root, err := filepath.Abs(options.repositoryRoot)
	if err != nil {
		return fmt.Errorf("resolve repository root: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve repository root symlinks: %w", err)
	}

	current, err := readAlignedReleaseVersion(root)
	if err != nil {
		return err
	}
	next, err := nextVersion(current, options.bump)
	if err != nil {
		return err
	}

	owned, err := prepareVersionFiles(root, current, next, options.date)
	if err != nil {
		return err
	}
	keepPreparedFiles := false
	defer func() {
		if keepPreparedFiles {
			return
		}
		if rollbackErr := restoreOwnedFiles(owned); rollbackErr != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("restore release metadata: %w", rollbackErr))
		}
	}()

	bundles, err := newReleaseWorkspace(root, "gograph-prepare-"+next+"-")
	if err != nil {
		return fmt.Errorf("create temporary release directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(bundles) }()

	artifacts, err := dependencies.build(ctx, root, bundles, next)
	if err != nil {
		return fmt.Errorf("build MCP bundles for %s: %w", next, err)
	}
	rendered, err := dependencies.render(next, artifacts)
	if err != nil {
		return fmt.Errorf("render server.json for %s: %w", next, err)
	}
	serverPath := filepath.Join(root, releaseServerFile)
	owned[2].updated = rendered
	if err := atomicWriteFile(serverPath, rendered, owned[2].mode); err != nil {
		return fmt.Errorf("write server.json for %s: %w", next, err)
	}
	if err := dependencies.verify(next, bundles, serverPath); err != nil {
		return fmt.Errorf("verify prepared bundles for %s: %w", next, err)
	}
	if err := dependencies.smoke(ctx, next, bundles); err != nil {
		return fmt.Errorf("smoke-test prepared bundle for %s: %w", next, err)
	}

	keepPreparedFiles = true
	_, err = fmt.Fprintf(
		dependencies.stdout,
		"Prepared release v%s (%s -> %s).\nCommit with:\n  git add %s && git commit -m %q\n",
		next, current, next,
		strings.Join(releaseOwnedPaths(), " "),
		releaseCommitMessage(current, next),
	)
	return err
}

func isValidReleaseDate(date string) bool {
	if len(date) != len(releaseDateLayout) {
		return false
	}
	parsed, err := time.Parse(releaseDateLayout, date)
	return err == nil && parsed.Format(releaseDateLayout) == date
}

func prepareReleaseNotes(contents []byte, next, date string) ([]byte, error) {
	if !isValidReleaseDate(date) {
		return nil, fmt.Errorf("invalid release date %q (want YYYY-MM-DD)", date)
	}
	sections := releasenotes.Parse(string(contents))
	if len(sections) == 0 {
		return nil, fmt.Errorf("%s contains no release sections", releaseNotesFile)
	}
	unreleasedCount := 0
	for _, section := range sections {
		if section.Version == "Unreleased" {
			unreleasedCount++
		}
	}
	if unreleasedCount > 1 {
		return nil, fmt.Errorf("%s contains %d ## Unreleased headings, want at most 1", releaseNotesFile, unreleasedCount)
	}

	targetVersion := "v" + next
	if sections[0].Version == targetVersion {
		if unreleasedCount > 0 {
			return nil, fmt.Errorf("%s contains ## Unreleased after %s", releaseNotesFile, targetVersion)
		}
		if !isValidReleaseDate(sections[0].Date) {
			return nil, fmt.Errorf("%s section %s has invalid date %q (want YYYY-MM-DD)", releaseNotesFile, targetVersion, sections[0].Date)
		}
		if strings.TrimSpace(sections[0].Body) == "" {
			return nil, fmt.Errorf("%s section %s has an empty body", releaseNotesFile, targetVersion)
		}
		return contents, nil
	}

	if sections[0].Version != "Unreleased" {
		return nil, fmt.Errorf("%s must start with ## Unreleased (or already have ## %s — YYYY-MM-DD), found %s", releaseNotesFile, targetVersion, sections[0].Version)
	}
	if strings.TrimSpace(sections[0].Body) == "" {
		return nil, fmt.Errorf("%s ## Unreleased section is empty; document release changes before preparing %s", releaseNotesFile, targetVersion)
	}

	lines := strings.Split(string(contents), "\n")
	matches := 0
	for index, line := range lines {
		trimmedCR := strings.TrimSuffix(line, "\r")
		if unreleasedHeadingLine.MatchString(trimmedCR) {
			matches++
			suffix := ""
			if len(trimmedCR) < len(line) {
				suffix = "\r"
			}
			lines[index] = "## " + targetVersion + " — " + date + suffix
		}
	}
	if matches != 1 {
		return nil, fmt.Errorf("%s matched %d ## Unreleased heading lines, want 1", releaseNotesFile, matches)
	}
	updated := strings.Join(lines, "\n")
	reparsed := releasenotes.Parse(updated)
	if len(reparsed) == 0 || reparsed[0].Version != targetVersion || reparsed[0].Date != date || strings.TrimSpace(reparsed[0].Body) == "" {
		return nil, fmt.Errorf("promoted %s failed validation for %s", releaseNotesFile, targetVersion)
	}
	return []byte(updated), nil
}

func requireReleaseNotesForVersion(root, version string) error {
	contents, err := os.ReadFile(filepath.Join(root, releaseNotesFile))
	if err != nil {
		return fmt.Errorf("read %s: %w", releaseNotesFile, err)
	}
	sections := releasenotes.Parse(string(contents))
	if len(sections) == 0 {
		return fmt.Errorf("%s contains no release sections", releaseNotesFile)
	}
	targetVersion := "v" + version
	if sections[0].Version != targetVersion {
		return fmt.Errorf("%s first section is %q, want %q", releaseNotesFile, sections[0].Version, targetVersion)
	}
	if !isValidReleaseDate(sections[0].Date) {
		return fmt.Errorf("%s section %s has invalid date %q (want YYYY-MM-DD)", releaseNotesFile, targetVersion, sections[0].Date)
	}
	if strings.TrimSpace(sections[0].Body) == "" {
		return fmt.Errorf("%s section %s has an empty body", releaseNotesFile, targetVersion)
	}
	for _, section := range sections[1:] {
		if section.Version == "Unreleased" {
			return fmt.Errorf("%s contains ## Unreleased after %s", releaseNotesFile, targetVersion)
		}
	}
	return nil
}
