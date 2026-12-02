package session

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ozgurcd/gograph/internal/rootfind"
	"github.com/ozgurcd/gograph/internal/sourcefs"
)

const (
	gographDir           = ".gograph"
	relSessionsDir       = ".gograph/sessions"
	relActivePointerPath = ".gograph/active_session.json"
)

var sessionIDPattern = regexp.MustCompile(`\A[a-zA-Z0-9_]+\z`)

// FindGographRoot walks up from the current working directory until it finds a
// directory that already contains a ".gograph" subdirectory (i.e. the project
// root where `gograph build` was run). Falls back to "." when none is found so
// that existing behaviour and tests that chdir to a fresh temp dir are
// unaffected.
//
// This is a thin wrapper around rootfind.FindRoot() kept for backward
// compatibility.
func FindGographRoot() string {
	return rootfind.FindRoot()
}

func sessionRoot(root string) string {
	if root != "" {
		return root
	}
	return FindGographRoot()
}

func sessionsDirAt(root string) string {
	return filepath.Join(sessionRoot(root), relSessionsDir)
}

func sessionsDirAbs() string {
	return sessionsDirAt("")
}

func activePointerPathAt(root string) string {
	return filepath.Join(sessionRoot(root), relActivePointerPath)
}

func activePointerPathAbs() string {
	return activePointerPathAt("")
}

// sessionStore keeps every session operation anchored to the project root.
// sourcefs.Open uses os.OpenRoot, which follows an explicitly supplied root
// symlink while rejecting symlinks in descendant paths.
type sessionStore struct {
	rootPath string
	files    *sourcefs.Reader
}

func openSessionStore(root string) (*sessionStore, error) {
	rootPath := sessionRoot(root)
	files, err := sourcefs.Open(rootPath)
	if err != nil {
		return nil, fmt.Errorf("open session project root: %w", err)
	}
	return &sessionStore{rootPath: rootPath, files: files}, nil
}

func (s *sessionStore) close() {
	if s != nil && s.files != nil {
		_ = s.files.Close()
	}
}

func validateSessionID(sessionID string) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return fmt.Errorf("invalid session ID %q: only letters, digits, and underscores are allowed", sessionID)
	}
	return nil
}

var sessionWordUnsafe = regexp.MustCompile("[^a-zA-Z0-9_]")

// SessionWordRule tells callers which characters a session word keeps.
const SessionWordRule = "a session word keeps only letters, digits and underscores, so fix-parser becomes fixparser; audit accepts the word as typed"

// CleanSessionWord drops every character a session ID cannot hold, so
// create and audit agree on the word ("fix-audit" becomes "fixaudit").
func CleanSessionWord(word string) string {
	return sessionWordUnsafe.ReplaceAllString(word, "")
}

func sessionLogPath(sessionID string) (string, error) {
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}
	return filepath.Join(relSessionsDir, fmt.Sprintf("session_%s.jsonl", sessionID)), nil
}

func (s *sessionStore) activeSessionID() (string, error) {
	data, err := s.files.ReadRegularFile(relActivePointerPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read active pointer: %w", err)
	}

	var ptr ActiveSessionPointer
	if err := json.Unmarshal(data, &ptr); err != nil {
		return "", fmt.Errorf("unmarshal active pointer: %w", err)
	}
	if err := validateSessionID(ptr.ActiveSessionID); err != nil {
		return "", fmt.Errorf("read active pointer: %w", err)
	}
	return ptr.ActiveSessionID, nil
}

func sessionIDFromEntry(entry os.DirEntry) (string, bool, error) {
	name := entry.Name()
	if !strings.HasPrefix(name, "session_") || !strings.HasSuffix(name, ".jsonl") {
		return "", false, nil
	}
	info, err := entry.Info()
	if err != nil {
		return "", true, fmt.Errorf("inspect session log %q: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return "", true, fmt.Errorf("unsafe session log %q: entry is not a regular file", name)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(name, "session_"), ".jsonl")
	if err := validateSessionID(id); err != nil {
		return "", true, err
	}
	return id, true, nil
}

// ActiveSessionPointer tracks the currently active session ID.
type ActiveSessionPointer struct {
	ActiveSessionID string `json:"active_session_id"`
}

// SessionStartEntry logs the start of a session.
type SessionStartEntry struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
	CreatedAt string `json:"created_at"`
	// Intention is the session's default rationale, used by calls that
	// supply none.
	Intention string `json:"intention,omitempty"`
}

// SessionEndEntry logs the termination of a session.
type SessionEndEntry struct {
	Type    string `json:"type"`
	EndedAt string `json:"ended_at"`
	Status  string `json:"status"`
}

// CommandLogEntry logs telemetry metadata for an executed command.
type CommandLogEntry struct {
	Type        string   `json:"type"`
	Timestamp   string   `json:"timestamp"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Intention   string   `json:"intention"`
	ExecutionMs int64    `json:"execution_ms"`
	Status      string   `json:"status"`
}

// GetActiveSessionID retrieves the currently active session ID if it exists.
func GetActiveSessionID() (string, error) {
	return GetActiveSessionIDAt("")
}

// GetActiveSessionIDAt retrieves the active session rooted at a specific project.
func GetActiveSessionIDAt(root string) (string, error) {
	store, err := openSessionStore(root)
	if err != nil {
		return "", err
	}
	defer store.close()
	return store.activeSessionID()
}

// StartSession initializes a new session and writes the active session pointer.
func StartSession(customWord string) (string, error) {
	return StartSessionAt("", customWord)
}

// StartSessionAt starts a session under the specified project root.
func StartSessionAt(root, customWord string) (string, error) {
	store, err := openSessionStore(root)
	if err != nil {
		return "", err
	}
	defer store.close()

	// 1. Check if a session is already active
	activeID, err := store.activeSessionID()
	if err != nil {
		return "", err
	}
	if activeID != "" {
		return "", fmt.Errorf("a session is already active: %q. Please end it first", activeID)
	}

	// 2. Generate unique session ID
	timestamp := time.Now().Format("20060102_150405")
	var sessionID string
	if customWord != "" {
		cleanWord := CleanSessionWord(customWord)
		if cleanWord == "" {
			cleanWord = "custom"
		}
		sessionID = fmt.Sprintf("%s_%s", cleanWord, timestamp)
	} else {
		// Generate 6 random hex characters
		randBytes := make([]byte, 3)
		_, _ = rand.Read(randBytes)
		randSlug := hex.EncodeToString(randBytes)
		sessionID = fmt.Sprintf("session_%s_%s", randSlug, timestamp)
	}

	// 3. Ensure directories exist
	if err := store.files.EnsureRealDirectory(relSessionsDir, 0755); err != nil {
		return "", fmt.Errorf("create sessions directory: %w", err)
	}

	// 4. Create and write the session start log
	logFilePath, err := sessionLogPath(sessionID)
	if err != nil {
		return "", err
	}

	startEntry := SessionStartEntry{
		Type:      "session_start",
		SessionID: sessionID,
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	startBytes, _ := json.Marshal(startEntry)
	if err := store.files.WriteRegularFile(logFilePath, append(startBytes, '\n'), 0644, true); err != nil {
		return "", fmt.Errorf("create session log file: %w", err)
	}

	// 5. Write the active session pointer
	ptr := ActiveSessionPointer{ActiveSessionID: sessionID}
	ptrBytes, _ := json.MarshalIndent(ptr, "", "  ")
	if err := store.files.WriteRegularFile(relActivePointerPath, ptrBytes, 0644, true); err != nil {
		return "", fmt.Errorf("write active session pointer: %w", err)
	}

	return sessionID, nil
}

// EndSession ends the currently active session.
func EndSession() (string, error) {
	return EndSessionAt("")
}

// EndSessionAt ends the active session under the specified project root.
func EndSessionAt(root string) (string, error) {
	store, err := openSessionStore(root)
	if err != nil {
		return "", err
	}
	defer store.close()

	// 1. Get active session ID
	activeID, err := store.activeSessionID()
	if err != nil {
		return "", err
	}
	if activeID == "" {
		return "", fmt.Errorf("no active session to end")
	}

	// 2. Append end entry to log file
	logFilePath, err := sessionLogPath(activeID)
	if err != nil {
		return activeID, err
	}
	endEntry := SessionEndEntry{
		Type:    "session_end",
		EndedAt: time.Now().Format(time.RFC3339),
		Status:  "completed",
	}
	endBytes, _ := json.Marshal(endEntry)
	if err := store.files.AppendRegularFile(logFilePath, append(endBytes, '\n')); err != nil {
		// If log file was manually deleted, still allow clean teardown of the active pointer
		_ = store.files.RemoveRegularFile(relActivePointerPath)
		return activeID, fmt.Errorf("open session log for append: %w (pointer cleaned up)", err)
	}

	// 3. Remove the active pointer file
	if err := store.files.RemoveRegularFile(relActivePointerPath); err != nil {
		return activeID, fmt.Errorf("remove active pointer: %w", err)
	}

	return activeID, nil
}

// LogCommand Telemetry records command execution details inside the active session log if present.
func LogCommand(command string, args []string, intention string, elapsed time.Duration, status string) error {
	return LogCommandAt("", command, args, intention, elapsed, status)
}

// LogCommandAt records command metadata under the specified project root.
func LogCommandAt(root, command string, args []string, intention string, elapsed time.Duration, status string) error {
	if command == "hook-guard" && status == "success" {
		return nil // Skip logging successful meta hook checks to keep the log clean
	}

	store, err := openSessionStore(root)
	if err != nil {
		return nil // Preserve telemetry's best-effort contract.
	}
	defer store.close()

	activeID, err := store.activeSessionID()
	if err != nil || activeID == "" {
		return nil // No active session to log to
	}

	logFilePath, err := sessionLogPath(activeID)
	if err != nil {
		return err
	}

	safeArgs := redactArgs(args)

	entry := CommandLogEntry{
		Type:        "command",
		Timestamp:   time.Now().Format(time.RFC3339),
		Command:     command,
		Args:        safeArgs,
		Intention:   intention,
		ExecutionMs: elapsed.Milliseconds(),
		Status:      status,
	}

	entryBytes, _ := json.Marshal(entry)
	if err := store.files.AppendRegularFile(logFilePath, append(entryBytes, '\n')); err != nil {
		return fmt.Errorf("write command log entry: %w", err)
	}

	return nil
}

func redactArgs(args []string) []string {
	sensitivePatterns := []string{"--config=", "--session=", "session_", "session/", ".gograph/"}
	redacted := make([]string, len(args))
	for i, arg := range args {
		for _, pattern := range sensitivePatterns {
			if strings.Contains(arg, pattern) {
				redacted[i] = "***REDACTED***"
				goto nextArg
			}
		}
		redacted[i] = arg
	nextArg:
	}
	return redacted
}

// GenericLogLine represents any log line parsed from a JSONL session file.
type GenericLogLine struct {
	Type        string   `json:"type"`
	SessionID   string   `json:"session_id"`
	CreatedAt   string   `json:"created_at"`
	EndedAt     string   `json:"ended_at"`
	Timestamp   string   `json:"timestamp"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Intention   string   `json:"intention"`
	ExecutionMs int64    `json:"execution_ms"`
	Status      string   `json:"status"`
	// ActiveSessions is set only on unattributed.jsonl entries.
	ActiveSessions []string `json:"active_sessions,omitempty"`
}

// AuditReport holds the calculated compliance and success metrics of a session.
type AuditReport struct {
	InvocationErrorCount    int      `json:"invocation_error_count"`
	InvocationErrors        []string `json:"invocation_errors,omitempty"`
	ComposabilityDefinition string   `json:"composability_definition"`
	SessionID               string   `json:"session_id"`
	// SessionIDs lists the sessions graded together when the audit names a
	// session word rather than one session.
	SessionIDs      []string `json:"session_ids,omitempty"`
	Status          string   `json:"status"`
	CreatedAt       string   `json:"created_at"`
	EndedAt         string   `json:"ended_at"`
	DurationSeconds float64  `json:"duration_seconds"`
	TotalCommands   int      `json:"total_commands"`
	SuccessCount    int      `json:"success_count"`
	FailureCount    int      `json:"failure_count"`
	// FailedCommands names each failed command with its arguments, time and
	// intention ("2026-12-02T19:25:55Z source Nope (intention: try)").
	FailedCommands     []string `json:"failed_commands,omitempty"`
	SuccessRate        float64  `json:"success_rate"`
	PlanRun            bool     `json:"plan_run"`
	ReviewRun          bool     `json:"review_run"`
	PlanSymbols        []string `json:"plan_symbols,omitempty"`
	ReviewTargets      []string `json:"review_targets,omitempty"`
	UnselectedPlan     int      `json:"unselected_plan,omitempty"`
	UnselectedReview   int      `json:"unselected_review,omitempty"`
	UnattributedPlan   int      `json:"unattributed_plan,omitempty"`
	UnattributedReview int      `json:"unattributed_review,omitempty"`
	JournalDropped     int      `json:"journal_dropped,omitempty"`
	ComposedCount      int      `json:"composed_count"`
	RawQueryCount      int      `json:"raw_query_count"`
	Composability      float64  `json:"composability"`
	ComplianceScore    float64  `json:"compliance_score"`
	Grade              string   `json:"grade"`
	Recommendations    []string `json:"recommendations"`
}

// FindMostRecentSessionID finds the session log file with the newest modification time.
func FindMostRecentSessionID() (string, error) {
	return FindMostRecentSessionIDAt("")
}

// FindMostRecentSessionIDAt finds the newest session under a project root.
func FindMostRecentSessionIDAt(root string) (string, error) {
	store, err := openSessionStore(root)
	if err != nil {
		return "", err
	}
	defer store.close()
	return store.findMostRecentSessionID()
}

func (s *sessionStore) findMostRecentSessionID() (string, error) {
	files, err := s.files.ReadDirectory(relSessionsDir)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("no session has been created in this repository yet (gograph session create starts one)")
	}
	if err != nil {
		return "", fmt.Errorf("read sessions directory: %w", err)
	}

	var newestID string
	var newestTime time.Time

	for _, f := range files {
		id, matches, err := sessionIDFromEntry(f)
		if err != nil {
			return "", err
		}
		if !matches {
			continue
		}
		info, err := f.Info()
		if err != nil {
			return "", fmt.Errorf("inspect session log %q: %w", f.Name(), err)
		}
		if newestID == "" || info.ModTime().After(newestTime) {
			newestID = id
			newestTime = info.ModTime()
		}
	}

	if newestID == "" {
		return "", fmt.Errorf("no session logs found in %s", filepath.Join(s.rootPath, relSessionsDir))
	}

	return newestID, nil
}

// RunAudit parses and scores a session for agent compliance and success rates.
func RunAudit(sessionID string, jsonMode bool) int {
	return RunAuditTo(sessionID, jsonMode, os.Stdout, os.Stderr)
}

// RunAuditTo parses and scores a session, writing only to the supplied
// streams. Server callers use this to avoid replacing process-global stdout.
func RunAuditTo(sessionID string, jsonMode bool, stdout, stderr io.Writer) int {
	return RunAuditToAt("", sessionID, jsonMode, stdout, stderr)
}

// RunAuditToAt audits a session under a specific project root.
func RunAuditToAt(root, sessionID string, jsonMode bool, stdout, stderr io.Writer) int {
	store, openErr := openSessionStore(root)
	if openErr != nil {
		_, _ = fmt.Fprintf(stderr, "Error opening session project: %v\n", openErr)
		return 1
	}
	defer store.close()

	var err error
	if sessionID == "" {
		sessionID, err = store.findMostRecentSessionID()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error locating session: %v\n", err)
			return 1
		}
	}

	ids, err := store.auditSessionIDs(sessionID)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error opening session log: %v\n", err)
		return 1
	}
	type sessionLog struct {
		id    string
		lines []GenericLogLine
	}
	var logs []sessionLog
	for _, id := range ids {
		relLogFilePath, err := sessionLogPath(id)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error opening session log: %v\n", err)
			return 1
		}
		logFilePath := filepath.Join(store.rootPath, relLogFilePath)
		data, err := store.files.ReadRegularFile(relLogFilePath)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Error opening session log %q: %v\n", logFilePath, err)
			return 1
		}
		var lines []GenericLogLine
		scanner := bufio.NewScanner(bytes.NewReader(data))
		for scanner.Scan() {
			text := scanner.Text()
			if strings.TrimSpace(text) == "" {
				continue
			}
			var line GenericLogLine
			if err := json.Unmarshal([]byte(text), &line); err == nil {
				lines = append(lines, line)
			}
		}
		if len(lines) == 0 {
			_, _ = fmt.Fprintf(stderr, "Error: session log %q is empty or corrupt\n", logFilePath)
			return 1
		}
		logs = append(logs, sessionLog{id: id, lines: lines})
	}

	// 1. Accumulate metrics over every selected session: a task split across
	// sessions created with one word is graded as a whole.
	var start time.Time
	var end time.Time
	status := "Completed"
	var totalCommands, successCount, failureCount int
	var failedCommands []string
	var planRun, reviewRun bool
	var composedCount, rawQueryCount int
	var invocationErrors []string
	planSet, reviewSet := map[string]bool{}, map[string]bool{}
	var unselected, unattributed planReviewCount
	var journalDropped int

	for _, log := range logs {
		var sessionStart, sessionEnd time.Time
		ended := false
		for _, l := range log.lines {
			switch l.Type {
			case "session_start":
				sessionStart, _ = time.Parse(time.RFC3339, l.CreatedAt)
			case "session_end":
				sessionEnd, _ = time.Parse(time.RFC3339, l.EndedAt)
				ended = true
			case "command":
				totalCommands++
				if l.Status == "invocation_error" {
					invocationErrors = append(invocationErrors, l.Command)
					continue
				}
				if l.Status == "success" {
					successCount++
				} else {
					failureCount++
					failed := strings.TrimSpace(l.Timestamp + " " + strings.Join(append([]string{l.Command}, l.Args...), " "))
					if l.Intention != "" {
						failed += " (intention: " + l.Intention + ")"
					}
					failedCommands = append(failedCommands, failed)
				}

				// Trace command signatures
				switch l.Command {
				case "plan":
					planRun = true
					composedCount++
					planSet = addCoverage(planSet, l.Args)
				case "review":
					reviewRun = true
					composedCount++
					reviewSet = addCoverage(reviewSet, l.Args)
				case "context", "explain", "api", "changes", "mutate":
					composedCount++
				case "node", "callers", "callees", "source":
					rawQueryCount++
				}
			}
		}
		if !ended {
			status = "In Progress"
		}
		if sessionEnd.IsZero() && !sessionStart.IsZero() {
			lastLine := log.lines[len(log.lines)-1]
			if lastLine.Timestamp != "" {
				sessionEnd, _ = time.Parse(time.RFC3339, lastLine.Timestamp)
			} else {
				sessionEnd = time.Now()
			}
		}
		if !sessionStart.IsZero() && (start.IsZero() || sessionStart.Before(start)) {
			start = sessionStart
		}
		if sessionEnd.After(end) {
			end = sessionEnd
		}
		credited, notCredited, dropped := creditUnselected(store, log.id, planSet, reviewSet)
		unselected.plan += credited.plan
		unselected.review += credited.review
		// The unattributed journal is shared, so its counts are not summed.
		unattributed, journalDropped = notCredited, dropped
	}
	planRun = planRun || unselected.plan > 0
	reviewRun = reviewRun || unselected.review > 0

	duration := max(end.Sub(start), 0)

	successRate := 100.0
	if successCount+failureCount > 0 {
		successRate = (float64(successCount) / float64(successCount+failureCount)) * 100.0
	}

	var planContrib, reviewContrib, composedContrib float64
	if planRun {
		planContrib = 35.0
	}
	if reviewRun {
		reviewContrib = 35.0
	}

	composability := 100.0
	if composedCount+rawQueryCount > 0 {
		composability = (float64(composedCount) / float64(composedCount+rawQueryCount)) * 100.0
	}
	composedContrib = composability * 0.30

	complianceScore := planContrib + reviewContrib + composedContrib

	var grade string
	switch {
	case complianceScore >= 90.0:
		grade = "A (Highly Compliant)"
	case complianceScore >= 80.0:
		grade = "B (Good Compliance)"
	case complianceScore >= 70.0:
		grade = "C (Needs Improvement)"
	default:
		grade = "F (Non-Compliant)"
	}

	var recs []string
	if !planRun {
		recs = append(recs, "Agent failed to execute 'plan <symbol>' before modifying code. Advise the agent to run 'plan <symbol>' to analyze downstreams and mapped tests.")
	}
	if !reviewRun {
		recs = append(recs, "Agent failed to execute 'review --uncommitted' or 'review <symbol>' to verify its edits. Instruct the agent to run 'review --uncommitted' post-edit.")
	}
	if len(ids) == 1 {
		if word, ok := sessionWord(ids[0]); ok {
			if siblings, err := store.auditSessionIDs(word); err == nil && len(siblings) > 1 {
				recs = append(recs, fmt.Sprintf("%d sessions were created with the word %q; run 'gograph session audit %s' to grade them together.", len(siblings), word, word))
			}
		}
	}
	if rawQueryCount > 3 && composedCount == 0 {
		recs = append(recs, "Agent executed multiple individual raw queries (node/callers/callees) instead of the composed single-call 'context' tool. Prompt the agent to use 'context <symbol>' to save API context window tokens.")
	}

	report := AuditReport{
		InvocationErrorCount:    len(invocationErrors),
		InvocationErrors:        invocationErrors,
		ComposabilityDefinition: "Share of composed queries (plan, review, context, explain, api, changes, mutate) among composed and raw queries (node, callers, callees, source); invocation errors excluded. Measures command mix, not correctness or token savings.",
		SessionID:               auditLabel(sessionID, ids),
		SessionIDs:              auditSessionList(ids),
		Status:                  status,
		CreatedAt:               start.Format(time.RFC3339),
		EndedAt:                 end.Format(time.RFC3339),
		DurationSeconds:         duration.Seconds(),
		TotalCommands:           totalCommands,
		SuccessCount:            successCount,
		FailureCount:            failureCount,
		FailedCommands:          failedCommands,
		SuccessRate:             successRate,
		PlanRun:                 planRun,
		ReviewRun:               reviewRun,
		PlanSymbols:             sortedKeys(planSet),
		ReviewTargets:           sortedKeys(reviewSet),
		UnselectedPlan:          unselected.plan,
		UnselectedReview:        unselected.review,
		UnattributedPlan:        unattributed.plan,
		UnattributedReview:      unattributed.review,
		JournalDropped:          journalDropped,
		ComposedCount:           composedCount,
		RawQueryCount:           rawQueryCount,
		Composability:           composability,
		ComplianceScore:         complianceScore,
		Grade:                   grade,
		Recommendations:         recs,
	}

	output, err := formatAudit(report, jsonMode, duration)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error formatting session audit: %v\n", err)
		return 1
	}
	if _, err := io.WriteString(stdout, output); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error writing session audit: %v\n", err)
		return 1
	}
	return 0
}

// addCoverage records the symbol or mode a plan/review call named.
func addCoverage(set map[string]bool, args []string) map[string]bool {
	if len(args) > 0 {
		set[args[0]] = true
	}
	return set
}

func sortedKeys(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// planReviewCount counts plan and review calls.
type planReviewCount struct{ plan, review int }

// creditUnselected reads the unselected plan/review journal for one session.
// An entry is credited, and its coverage added to the sets, only when implicit
// adoption would have chosen this session (the journal records that choice when
// the call is made). An entry that names this session among the active ones but
// was not adopted could belong to any of them: it is counted as unattributed,
// never credited. dropped counts calls that named this session but did not fit
// the journal. Entries that do not name this session, or lack the active list,
// are ignored.
func creditUnselected(store *sessionStore, sessionID string, planSet, reviewSet map[string]bool) (credited, unattributed planReviewCount, dropped int) {
	data, err := store.files.ReadRegularFile(relUnattributedJournal)
	if err != nil {
		return credited, unattributed, 0
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(nil, len(data)+1)
	for scanner.Scan() {
		var l unattributedLogEntry
		if json.Unmarshal(scanner.Bytes(), &l) != nil || !slices.Contains(l.ActiveSessions, sessionID) {
			continue
		}
		if l.Type == journalDroppedType {
			dropped += l.calls()
			continue
		}
		if l.Status != "success" {
			continue
		}
		exact := l.AdoptableSession == sessionID
		switch l.Command {
		case "plan":
			if !exact {
				unattributed.plan += l.calls()
				continue
			}
			credited.plan += l.calls()
			addCoverage(planSet, l.Args)
		case "review":
			if !exact {
				unattributed.review += l.calls()
				continue
			}
			credited.review += l.calls()
			addCoverage(reviewSet, l.Args)
		}
	}
	return credited, unattributed, dropped
}

func formatAudit(report AuditReport, jsonMode bool, duration time.Duration) (string, error) {
	if jsonMode {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return "", err
		}
		return string(data) + "\n", nil
	}

	var output strings.Builder
	write := func(format string, args ...any) {
		_, _ = fmt.Fprintf(&output, format, args...)
	}
	write("%s\n", strings.Repeat("=", 80))
	write("GOGRAPH AGENT SESSION AUDIT\n")
	write("%s\n", strings.Repeat("=", 80))
	write("Session ID      : %s\n", report.SessionID)
	if len(report.SessionIDs) > 0 {
		write("Sessions        : %d graded together (%s)\n", len(report.SessionIDs), strings.Join(report.SessionIDs, ", "))
	}
	write("Status          : %s\n", report.Status)
	write("Created At      : %s\n", report.CreatedAt)
	write("Ended At        : %s\n", report.EndedAt)
	write("Duration        : %v\n\n", duration.Round(time.Second))
	write("━━━ METRICS ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")
	write("Total Commands  : %d\n", report.TotalCommands)
	write("Successful      : %d\n", report.SuccessCount)
	write("Failed          : %d\n", report.FailureCount)
	for _, command := range report.FailedCommands {
		write("  - %s\n", command)
	}
	write("Invocation errors: %d (excluded from compliance)\n", report.InvocationErrorCount)
	for _, command := range report.InvocationErrors {
		write("  - %s\n", command)
	}
	write("Success Rate    : %.1f%%\n\n", report.SuccessRate)
	write("━━━ COMPLIANCE SCORE ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")
	write("Plan Rule Run   : %t (Weight: 35%%)\n", report.PlanRun)
	write("Review Rule Run : %t (Weight: 35%%)\n", report.ReviewRun)
	write("Plan symbols    : %s\n", strings.Join(report.PlanSymbols, ", "))
	write("Review targets  : %s\n", strings.Join(report.ReviewTargets, ", "))
	if report.UnselectedPlan+report.UnselectedReview > 0 {
		write("Credited from unselected calls made while this was the only active session: plan %d, review %d.\n", report.UnselectedPlan, report.UnselectedReview)
	}
	if report.UnattributedPlan+report.UnattributedReview > 0 {
		write("Unattributed (NOT credited): plan %d, review %d unselected calls ran while several sessions were active. Select a session with --session-id or GOGRAPH_SESSION to attribute them.\n", report.UnattributedPlan, report.UnattributedReview)
	}
	if report.JournalDropped > 0 {
		write("Journal full: %d unselected plan/review calls made while this session was active were not recorded and are not credited.\n", report.JournalDropped)
	}
	write("Composability   : %.1f%% (Weight: 30%%)\n\n", report.Composability)
	write("%s\n\n", report.ComposabilityDefinition)
	write("Overall Score   : %.1f%%\n", report.ComplianceScore)
	write("Compliance Grade: %s\n\n", report.Grade)
	write("━━━ RECOMMENDATIONS ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━\n")
	if len(report.Recommendations) > 0 {
		for _, recommendation := range report.Recommendations {
			write("* %s\n", recommendation)
		}
	} else {
		write("Perfect! AI agent followed all core compliance and efficiency workflow rules.\n")
	}
	write("%s\n", strings.Repeat("=", 80))
	return output.String(), nil
}

// CleanupSessions deletes all inactive session JSONL logs. If no session is active, it deletes all logs.
func CleanupSessions() (int, error) {
	return CleanupSessionsAt("")
}

// CleanupSessionsAt removes inactive sessions under a specific project root.
func CleanupSessionsAt(root string) (int, error) {
	store, err := openSessionStore(root)
	if err != nil {
		return 0, err
	}
	defer store.close()

	files, err := store.files.ReadDirectory(relSessionsDir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read sessions directory: %w", err)
	}

	activeID, err := store.activeSessionID()
	if err != nil {
		return 0, err
	}
	activeFileName := ""
	if activeID != "" {
		activeFileName = fmt.Sprintf("session_%s.jsonl", activeID)
	}

	type removableLog struct {
		path string
	}
	var removable []removableLog
	for _, f := range files {
		_, matches, err := sessionIDFromEntry(f)
		if err != nil {
			return 0, err
		}
		if !matches || activeFileName != "" && f.Name() == activeFileName {
			continue
		}
		removable = append(removable, removableLog{
			path: filepath.Join(relSessionsDir, f.Name()),
		})
	}

	deletedCount := 0
	for _, log := range removable {
		if err := store.files.RemoveRegularFile(log.path); err == nil {
			deletedCount++
		}
	}

	return deletedCount, nil
}

// SessionIntentionAt returns the default intention recorded when session id
// was created, or "" when it has none or its log cannot be read.
func SessionIntentionAt(root, id string) string {
	path, err := sessionLogPath(id)
	if err != nil {
		return ""
	}
	store, err := openSessionStore(root)
	if err != nil {
		return ""
	}
	defer store.close()
	data, err := store.files.ReadRegularFile(path)
	if err != nil {
		return ""
	}
	first, _, _ := bytes.Cut(data, []byte("\n"))
	var start SessionStartEntry
	if json.Unmarshal(first, &start) != nil || start.Type != "session_start" || start.SessionID != id {
		return ""
	}
	return start.Intention
}

// sessionWordSuffix matches the "_<date>_<time>_<nonce>" a session ID adds
// to its creation word.
var sessionWordSuffix = regexp.MustCompile(`^_[0-9]{8}_[0-9]{6}_[0-9a-f]{16}$`)

// auditSessionIDs resolves an audit selector: an existing session ID, or a
// creation word, which selects every session created with it, oldest first.
func (s *sessionStore) auditSessionIDs(selector string) ([]string, error) {
	// A creation word is accepted as typed: create drops the characters a
	// session ID cannot hold, so audit drops them too. A selector that looks
	// like a path is still rejected as an invalid ID.
	if validateSessionID(selector) != nil && !strings.ContainsAny(selector, `/\.`) {
		if word := CleanSessionWord(selector); word != "" {
			selector = word
		}
	}
	if err := validateSessionID(selector); err != nil {
		return nil, err
	}
	files, err := s.files.ReadDirectory(relSessionsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no session matches %q: no session has been created in this repository yet (gograph session create starts one)", selector)
	}
	if err != nil {
		return nil, fmt.Errorf("read sessions directory: %w", err)
	}
	var byWord []string
	for _, f := range files {
		id, matches, err := sessionIDFromEntry(f)
		if err != nil {
			return nil, err
		}
		if !matches {
			continue
		}
		if id == selector {
			return []string{id}, nil
		}
		if rest, ok := strings.CutPrefix(id, selector); ok && sessionWordSuffix.MatchString(rest) {
			byWord = append(byWord, id)
		}
	}
	if len(byWord) == 0 {
		return nil, fmt.Errorf("no session %q and no session created with that word", selector)
	}
	sort.Slice(byWord, func(i, j int) bool {
		return byWord[i][len(selector):] < byWord[j][len(selector):]
	})
	return byWord, nil
}

func auditLabel(selector string, ids []string) string {
	if len(ids) == 1 {
		return ids[0]
	}
	return selector
}

func auditSessionList(ids []string) []string {
	if len(ids) < 2 {
		return nil
	}
	return ids
}

// sessionWord returns the creation word of a session ID.
func sessionWord(id string) (string, bool) {
	parts := strings.Split(id, "_")
	if len(parts) < 4 {
		return "", false
	}
	word := strings.Join(parts[:len(parts)-3], "_")
	return word, sessionWordSuffix.MatchString(id[len(word):])
}
