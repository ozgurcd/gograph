package mcp

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

// maxAuditArgLength bounds one recorded argument value.
const maxAuditArgLength = 200

// mcpArgsAsCommandLine renders a tool call's arguments the way the CLI
// records its own: the selector (symbol, term, query, struct, file) as a
// positional word, true booleans as --name, other values as --name value,
// so session audits name what each MCP call asked for.
func mcpArgsAsCommandLine(req mcp.CallToolRequest) []string {
	args, ok := req.Params.Arguments.(map[string]any)
	if !ok || len(args) == 0 {
		return nil
	}
	clip := func(value string) string {
		if len(value) > maxAuditArgLength {
			return value[:maxAuditArgLength] + "…"
		}
		return value
	}
	var positional []string
	for _, key := range []string{"symbol", "term", "query", "struct", "file"} {
		if value, ok := args[key].(string); ok && value != "" {
			positional = append(positional, clip(value))
		}
	}
	keys := make([]string, 0, len(args))
	for key := range args {
		switch key {
		case "symbol", "term", "query", "struct", "file", "intention", "session_id":
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var flags []string
	for _, key := range keys {
		flag := "--" + strings.ReplaceAll(key, "_", "-")
		switch value := args[key].(type) {
		case bool:
			if value {
				flags = append(flags, flag)
			}
		case string:
			if value != "" {
				flags = append(flags, flag, clip(value))
			}
		case float64, int, int64:
			flags = append(flags, flag, fmt.Sprint(value))
		case []any:
			var items []string
			for _, item := range value {
				items = append(items, fmt.Sprint(item))
			}
			flags = append(flags, flag, clip(strings.Join(items, ",")))
		}
	}
	return append(positional, flags...)
}
