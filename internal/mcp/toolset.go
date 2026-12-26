package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// Tool sets for `gograph mcp --tools`.
const (
	ToolSetAll      = "all"
	ToolSetCore     = "core"
	ToolSetReadOnly = "read-only"
)

// callToolName is the core-set tool that reaches every unlisted tool.
const callToolName = "gograph_call"

// coreTools are listed directly by the core tool set: the read-only tools
// agents use most, plus every tool that writes by itself, so that its write
// annotations stay on a listed tool.
var coreTools = []string{
	"gograph_capabilities",
	"gograph_explore",
	"gograph_query",
	"gograph_source",
	"gograph_callers",
	"gograph_callees",
	"gograph_usages",
	"gograph_tests",
	"gograph_impact",
	"gograph_plan",
	"gograph_review",
	"gograph_context",
	"gograph_session_create",
	"gograph_session_end",
	"gograph_session_cleanup",
	"gograph_boundaries_create",
	"gograph_wiki",
}

// readOnlyTools is deliberately explicit: new tools must be reviewed before
// entering this profile. Unlike core it has no forwarding tool or sessions.
var readOnlyTools = []string{
	"gograph_capabilities", "gograph_explore", "gograph_query", "gograph_source",
	"gograph_focus", "gograph_callers", "gograph_callees", "gograph_usages",
	"gograph_tests", "gograph_impact", "gograph_plan", "gograph_review",
	"gograph_context", "gograph_stale", "gograph_stats",
}

func ReadOnlyToolNames() []string { return append([]string(nil), readOnlyTools...) }

func readOnlyToolAllowed(name string) bool {
	for _, allowed := range readOnlyTools {
		if name == allowed {
			return true
		}
	}
	return false
}

var toolNamePattern = regexp.MustCompile(`\bgograph_[a-z_]+`)

// withoutUnlistedTools returns value without the texts, at any depth, that name
// a tool the read-only set does not have.
func withoutUnlistedTools(value any) any {
	listed := func(text string) bool {
		for _, name := range toolNamePattern.FindAllString(text, -1) {
			if name != "gograph_graph_state" && !readOnlyToolAllowed(name) {
				return false
			}
		}
		return true
	}
	switch value := value.(type) {
	case string:
		if !listed(value) {
			return nil
		}
	case []string:
		return slices.DeleteFunc(slices.Clone(value), func(text string) bool { return !listed(text) })
	case map[string]any:
		kept := make(map[string]any, len(value))
		for key, entry := range value {
			if entry = withoutUnlistedTools(entry); entry != nil {
				kept[key] = entry
			}
		}
		return kept
	}
	return value
}

// ValidToolSet reports whether name is a supported --tools value.
func ValidToolSet(name string) bool {
	return name == ToolSetAll || name == ToolSetCore || name == ToolSetReadOnly
}

// CoreToolNames returns the tools the core set lists, with gograph_call.
func CoreToolNames() []string {
	return append(append([]string(nil), coreTools...), callToolName)
}

// ApplyCoreToolSet removes every tool outside coreTools from the listing and
// adds gograph_call, which lists, describes and runs the removed tools through
// their own handlers (routing, sessions, freshness and telemetry included).
// Serve applies it for --tools core; per-checkout scope servers never do.
func ApplyCoreToolSet(s *server.MCPServer) {
	core := make(map[string]bool, len(coreTools))
	for _, name := range coreTools {
		core[name] = true
	}
	hidden := map[string]server.ServerTool{}
	for name, tool := range s.ListTools() {
		if !core[name] {
			hidden[name] = *tool
		}
	}
	names := make([]string, 0, len(hidden))
	for name := range hidden {
		names = append(names, name)
	}
	sort.Strings(names)
	s.DeleteTools(names...)

	// Every tool that writes by itself is a core tool, so the unlisted tools
	// only write when --persist-refresh lets a refresh publish .gograph; the
	// call tool then carries that write in its annotations.
	readOnly, destructive, idempotent, openWorld := true, false, true, true
	for _, hiddenTool := range hidden {
		if hint := hiddenTool.Tool.Annotations.ReadOnlyHint; hint != nil && !*hint {
			readOnly, destructive = false, true
		}
	}
	tool := mcp.NewTool(callToolName,
		mcp.WithDescription("Run any gograph tool this server does not list (started with --tools core). Without `tool`, returns each available tool with its one-line summary; with `tool` and describe=true, returns its description and input schema; with `tool` and `arguments` (that tool's own arguments object, including root, session_id and intention), runs it and returns its answer. Tools that write by themselves (sessions, wiki, boundaries_create) are listed directly. CLI <command> is MCP gograph_<command>."),
		mcp.WithString("tool", mcp.Description("Tool name, e.g. gograph_concurrency")),
		mcp.WithObject("arguments", mcp.Description("Arguments of that tool")),
		mcp.WithBoolean("describe", mcp.Description("Return the tool's description and input schema instead of running it")),
	)
	tool.Annotations.ReadOnlyHint = &readOnly
	tool.Annotations.DestructiveHint = &destructive
	tool.Annotations.IdempotentHint = &idempotent
	tool.Annotations.OpenWorldHint = &openWorld
	s.AddTool(tool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, _ := request.Params.Arguments.(map[string]any)
		name, _ := args["tool"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			if _, ok := args["arguments"]; ok {
				return mcp.NewToolResultError("arguments need tool; call gograph_call without arguments to list the tools"), nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "%d tools are reachable through gograph_call (describe=true shows one's arguments):\n", len(names))
			for _, hiddenName := range names {
				fmt.Fprintf(&b, "%s: %s\n", hiddenName, firstSentence(hidden[hiddenName].Tool.Description))
			}
			return mcp.NewToolResultText(b.String()), nil
		}
		target, ok := hidden[name]
		if !ok && !strings.HasPrefix(name, "gograph_") {
			target, ok = hidden["gograph_"+name]
			name = "gograph_" + name
		}
		if !ok {
			if core[name] {
				return mcp.NewToolResultError(name + " is listed by this server; call it directly"), nil
			}
			return mcp.NewToolResultError(fmt.Sprintf("unknown tool %q; call gograph_call without tool to list the tools", name)), nil
		}
		if boolArg(args, "describe") {
			data, err := json.Marshal(map[string]any{"name": name, "description": target.Tool.Description, "inputSchema": target.Tool.InputSchema})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(string(data)), nil
		}
		inner := map[string]any{}
		if raw, exists := args["arguments"]; exists && raw != nil {
			object, ok := raw.(map[string]any)
			if !ok {
				return mcp.NewToolResultError("arguments must be an object"), nil
			}
			inner = object
		}
		forwarded := request
		forwarded.Params.Name = name
		forwarded.Params.Arguments = inner
		return target.Handler(ctx, forwarded)
	})
}

// toolSetCapabilities describes the listing for gograph_capabilities.
func toolSetCapabilities(toolSet string) map[string]any {
	if toolSet == ToolSetReadOnly {
		return map[string]any{"name": ToolSetReadOnly, "listed": ReadOnlyToolNames(),
			"note": "fixed analysis allowlist; no forwarding tool, session telemetry or persistent refresh"}
	}
	if toolSet != ToolSetCore {
		return map[string]any{"name": ToolSetAll, "note": "every tool is listed; gograph mcp --tools core lists a small core plus gograph_call"}
	}
	return map[string]any{"name": ToolSetCore, "listed": CoreToolNames(), "note": "gograph_call lists, describes and runs every other tool named under tools"}
}

// firstSentence returns the text up to the first ". " (or all of it), for a
// one-line tool summary.
func firstSentence(text string) string {
	if index := strings.Index(text, ". "); index >= 0 {
		return text[:index+1]
	}
	return text
}
