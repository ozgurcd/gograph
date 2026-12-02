package mcp

import (
	"reflect"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// TestMCPArgsAsCommandLine checks that audit records of MCP calls carry the
// selector and flags in the CLI's own form, without session bookkeeping.
func TestMCPArgsAsCommandLine(t *testing.T) {
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{
		"symbol": "Manager.Run", "uncommitted": true, "exact_only": false, "max_depth": float64(3),
		"package": "app", "session_id": "s", "intention": "why", "files": []any{"a.go", "b.go"},
	}
	got := mcpArgsAsCommandLine(req)
	want := []string{"Manager.Run", "--files", "a.go,b.go", "--max-depth", "3", "--package", "app", "--uncommitted"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if args := mcpArgsAsCommandLine(mcp.CallToolRequest{}); args != nil {
		t.Fatalf("no arguments record nothing: %q", args)
	}
}
