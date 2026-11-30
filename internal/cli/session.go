package cli

import (
	"fmt"
	"os"

	"github.com/ozgurcd/gograph/internal/session"
)

// commandIntention is this invocation's --intention; session create records
// it as the session's default intention.
var commandIntention string

// runSession manages the `--session` / `session` CLI subcommands.
func runSession(args []string) int {
	if len(args) == 0 {
		printSessionHelp()
		return 1
	}

	switch args[0] {
	case "create":
		customWord := ""
		if len(args) >= 2 {
			customWord = args[1]
		}
		sessionID, err := session.StartCallerSessionWithIntentionAt("", customWord, callerSessionID, session.OwnerCLI, commandIntention)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error starting session: %v\n", err)
			return 1
		}
		fmt.Printf("Session %q successfully created and activated.\n", sessionID)
		if cleaned := session.CleanSessionWord(customWord); cleaned != customWord {
			if cleaned == "" {
				cleaned = "session"
			}
			fmt.Printf("Note: the word %q was stored as %q (%s).\n", customWord, cleaned, session.SessionWordRule)
		}
		if commandIntention != "" {
			fmt.Printf("Calls in this session without --intention use its default: %q\n", commandIntention)
		}
		fmt.Printf("Use --session-id %s or GOGRAPH_SESSION=%s on this caller's commands.\n", sessionID, sessionID)
		fmt.Println("While it is the repository's only active session, CLI commands on this host without a selector use it automatically.")
		return 0

	case "end":
		selected := callerSessionID
		if len(args) >= 2 {
			if selected != "" && selected != args[1] {
				fmt.Fprintf(os.Stderr, "Error ending session: positional ID %q differs from selected session %q\n", args[1], selected)
				return 1
			}
			selected = args[1]
		}
		sessionID, err := session.EndCallerSessionAt("", selected)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error ending session: %v\n", err)
			return 1
		}
		fmt.Printf("Session %q successfully ended.\n", sessionID)
		return 0

	case "audit":
		sessionID := callerSessionID
		if len(args) >= 2 {
			sessionID = args[1]
		}
		return session.RunAudit(sessionID, jsonMode)

	case "cleanup":
		report, err := session.CleanupCallerSessionsReportAt("", callerSessionID)
		for _, line := range report.Lines() {
			fmt.Println(line)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error cleaning up sessions: %v\n", err)
			return 1
		}
		if report.ArchiveDir == "" {
			fmt.Println("Nothing to archive.")
		}
		return 0

	default:
		printSessionHelp()
		return 1
	}
}

func printSessionHelp() {
	fmt.Println("Usage:")
	fmt.Println("  Caller selection: --session-id ID or GOGRAPH_SESSION=ID; use the ID printed by create.")
	fmt.Println("  Without a selector, the repository's only active session is used when this host's CLI created it.")
	fmt.Println("  gograph session create [unique_identifier_word] [-i \"<task>\"]  - Starts a new audit session; -i sets the default intention")
	fmt.Println("  gograph session end [session_id]                 - Ends the selected (or named) audit session")
	fmt.Println("  gograph session audit [session_id]               - Audits and scores agent compliance & success")
	fmt.Println("  gograph session cleanup                          - Ends stale sessions, then moves inactive logs into .gograph/_to_delete/")
	fmt.Println("  Session words: " + session.SessionWordRule + ".")
	fmt.Println("  Abandoned sessions expire automatically: every command first ends other callers' CLI sessions idle")
	fmt.Println("  past GOGRAPH_SESSION_IDLE_LIMIT (default 2h; 0 or off disables) and sessions of exited MCP servers.")
}

func printSessionVerbHelp(verb string) bool {
	var usage, description, options string
	switch verb {
	case "create":
		usage = "create [unique_identifier_word] [-i \"<task>\"]"
		description = "Start an independent caller audit session. Returns an ID to pass as --session-id or GOGRAPH_SESSION. Other callers may create concurrently. With -i, the text becomes the session's default intention: calls in the session that omit --intention use it. Note: " + session.SessionWordRule + "; create prints the stored word when it differs."
	case "end":
		usage = "end"
		description = "End only the selected caller's session; refuses unselected callers while another session is active."
	case "audit":
		usage = "audit [session_id] [--json]"
		description = "Audit and score the selected session, or the latest session when omitted. A creation word (as typed to create, hyphens included) grades all sessions created with it."
		options = "  --json        Print the native structured audit result.\n"
	case "cleanup":
		usage = "cleanup"
		description = "Never deletes: moves files into .gograph/_to_delete/<UTC time>_<suffix>/. First ends other callers' CLI-owned sessions idle past the idle limit (GOGRAPH_SESSION_IDLE_LIMIT, default 2h) or MCP-owned sessions whose server process exited on this host (owners without metadata or on another host are kept), printing each, and archives an unselected legacy active_session.json; then archives ended logs. Preserves the selected session and refuses while any other caller is still live."
	default:
		return false
	}
	fmt.Printf("USAGE\n  gograph session %s\n\nDESCRIPTION\n  %s\n\nOPTIONS\n%s  --session-id ID  Select this caller's session (overrides GOGRAPH_SESSION).\n  --help, -h    Show this help without changing session state.\n", usage, description, options)
	return true
}
