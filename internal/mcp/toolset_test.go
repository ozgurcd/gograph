package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	mcppkg "github.com/ozgurcd/gograph/internal/mcp"
	"github.com/ozgurcd/gograph/internal/session"
)

func TestCoreToolSetListsCoreToolsAndCallReachesTheRest(t *testing.T) {
	g := packageScopeGraph(t)
	full := mcppkg.NewServer(g, mockRebuild(g), mockBuildGraph(), mockBuildBaseline(), "dev")
	fullSize := toolListSize(t, full.ListTools())

	s := mcppkg.NewServer(g, mockRebuild(g), mockBuildGraph(), mockBuildBaseline(), "dev", mcppkg.ServerOptions{ToolSet: mcppkg.ToolSetCore})
	mcppkg.ApplyCoreToolSet(s)
	tools := s.ListTools()
	var listed []string
	for name := range tools {
		listed = append(listed, name)
	}
	sort.Strings(listed)
	want := mcppkg.CoreToolNames()
	sort.Strings(want)
	if strings.Join(listed, ",") != strings.Join(want, ",") {
		t.Fatalf("core listing = %v, want %v", listed, want)
	}
	if coreSize := toolListSize(t, tools); coreSize*3 > fullSize {
		t.Fatalf("core tools/list is %d bytes, full %d; want under a third", coreSize, fullSize)
	}

	call := tools["gograph_call"].Handler
	run := func(args map[string]any) *mcp.CallToolResult {
		t.Helper()
		request := mcp.CallToolRequest{}
		request.Params.Name = "gograph_call"
		request.Params.Arguments = args
		result, err := call(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	text := func(result *mcp.CallToolResult) string { return result.Content[0].(mcp.TextContent).Text }

	if listing := text(run(map[string]any{})); !strings.Contains(listing, "gograph_strings: ") || strings.Contains(listing, "gograph_query:") || strings.Contains(listing, "gograph_wiki") {
		t.Fatalf("listing names unlisted read-only tools only:\n%s", listing)
	}
	var described struct {
		Name        string         `json:"name"`
		InputSchema map[string]any `json:"inputSchema"`
	}
	if err := json.Unmarshal([]byte(text(run(map[string]any{"tool": "gograph_literals", "describe": true}))), &described); err != nil || described.Name != "gograph_literals" || described.InputSchema["properties"] == nil {
		t.Fatalf("describe returns the schema: %+v err=%v", described, err)
	}
	// A short name works, and the call goes through the tool's own handler.
	if answer := text(run(map[string]any{"tool": "strings", "arguments": map[string]any{"term": "message", "package": "b"}})); !strings.Contains(answer, "beta message") || strings.Contains(answer, "alpha") {
		t.Fatalf("call runs gograph_strings with its arguments: %s", answer)
	}
	for _, args := range []map[string]any{
		{"tool": "gograph_query"},
		{"tool": "gograph_nosuch"},
		{"tool": "gograph_strings", "arguments": "term"},
		{"arguments": map[string]any{}},
	} {
		if result := run(args); !result.IsError {
			t.Errorf("%v must be refused, got %s", args, text(result))
		}
	}
}

func TestCoreToolSetCallCarriesPersistRefreshWrites(t *testing.T) {
	g := packageScopeGraph(t)
	for _, persist := range []bool{false, true} {
		s := mcppkg.NewServer(g, mockRebuild(g), mockBuildGraph(), mockBuildBaseline(), "dev", mcppkg.ServerOptions{ToolSet: mcppkg.ToolSetCore, PersistRefresh: persist})
		mcppkg.ApplyCoreToolSet(s)
		annotations := s.GetTool("gograph_call").Tool.Annotations
		if readOnly := *annotations.ReadOnlyHint; readOnly == persist {
			t.Errorf("persist=%v: gograph_call readOnly=%v", persist, readOnly)
		}
		request := mcp.CallToolRequest{}
		request.Params.Arguments = map[string]any{"tool": "gograph_strings", "arguments": map[string]any{"term": "message"}}
		if result, err := s.GetTool("gograph_call").Handler(context.Background(), request); err != nil || result.IsError {
			t.Errorf("persist=%v: call refused: %v %+v", persist, err, result)
		}
	}
}

func toolListSize(t *testing.T, tools map[string]*server.ServerTool) int {
	t.Helper()
	var list []mcp.Tool
	for _, tool := range tools {
		list = append(list, tool.Tool)
	}
	data, err := json.Marshal(map[string]any{"tools": list})
	if err != nil {
		t.Fatal(err)
	}
	return len(data)
}

func TestReadOnlyToolSetDisablesSessionOperations(t *testing.T) {
	g := packageScopeGraph(t)
	s := mcppkg.NewServer(g, mockRebuild(g), mockBuildGraph(), mockBuildBaseline(), "dev", mcppkg.ServerOptions{ToolSet: mcppkg.ToolSetReadOnly})
	if len(s.ListTools()) != len(mcppkg.ReadOnlyToolNames()) {
		t.Fatal("wrong read-only tool count")
	}
	for _, name := range mcppkg.ReadOnlyToolNames() {
		tool := s.GetTool(name)
		if tool == nil || !*tool.Tool.Annotations.ReadOnlyHint || *tool.Tool.Annotations.DestructiveHint {
			t.Fatalf("%s not read-only", name)
		}
	}
	for _, name := range []string{"gograph_call", "gograph_session_create", "gograph_wiki", "gograph_boundaries_create"} {
		if s.GetTool(name) != nil {
			t.Fatalf("unexpected %s", name)
		}
	}
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"term": "Run"}
	result, err := s.GetTool("gograph_query").Handler(context.Background(), req)
	if err != nil || result.IsError {
		t.Fatalf("query failed: %v %+v", err, result)
	}
	req.Params.Arguments = map[string]any{"term": "Run", "session_id": "test"}
	result, err = s.GetTool("gograph_query").Handler(context.Background(), req)
	if err != nil || !result.IsError {
		t.Fatalf("session_id must be refused: %v %+v", err, result)
	}
	if _, err := os.Stat(filepath.Join(g.Root, ".gograph")); !os.IsNotExist(err) {
		t.Fatalf("read-only query created repository state: %v", err)
	}
}

// A client must not be pointed to a tool that this set refuses.
func TestReadOnlyToolSetNamesOnlyItsTools(t *testing.T) {
	g := packageScopeGraph(t)
	s := mcppkg.NewServer(g, mockRebuild(g), mockBuildGraph(), mockBuildBaseline(), "dev", mcppkg.ServerOptions{ToolSet: mcppkg.ToolSetReadOnly})
	capabilities, err := s.GetTool("gograph_capabilities").Handler(context.Background(), mcp.CallToolRequest{})
	if err != nil || capabilities.IsError {
		t.Fatalf("capabilities: %v %+v", err, capabilities)
	}
	initialize, err := json.Marshal(s.HandleMessage(context.Background(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)))
	if err != nil || !strings.Contains(string(initialize), "read-only analysis allowlist") {
		t.Fatalf("initialize: %v %s", err, initialize)
	}
	allowed := map[string]bool{"gograph_graph_state": true}
	for _, name := range mcppkg.ReadOnlyToolNames() {
		allowed[name] = true
	}
	for place, text := range map[string]string{"capabilities": capabilities.Content[0].(mcp.TextContent).Text, "instructions": string(initialize)} {
		for _, name := range regexp.MustCompile(`\bgograph_[a-z_]+`).FindAllString(text, -1) {
			if !allowed[name] {
				t.Errorf("%s name %s, which this set does not have", place, name)
			}
		}
	}
	for _, section := range []string{`"limitations"`, `"graph_state"`, `"impact_certainty"`, `"read-only"`} {
		if !strings.Contains(capabilities.Content[0].(mcp.TextContent).Text, section) {
			t.Errorf("capabilities lost %s", section)
		}
	}
}

func TestReadOnlyToolSetPreservesAbandonedSessions(t *testing.T) {
	g := packageScopeGraph(t)
	// Establish a CLI session that the normal server's expiration sweep
	// would end; a read-only server must not touch the files.
	t.Setenv(session.IdleLimitEnv, "1s")
	id, err := session.StartCallerSessionOwnedAt(g.Root, "idle", "", session.OwnerCLI)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(g.Root, ".gograph", "sessions")
	log := filepath.Join(dir, "session_"+id+".jsonl")
	active := filepath.Join(dir, "session_"+id+".active")
	old := []byte(fmt.Sprintf(`{"type":"session_start","session_id":"%s","created_at":"2000-01-01T00:00:00Z"}`+"\n", id))
	if err := os.WriteFile(log, old, 0o644); err != nil {
		t.Fatal(err)
	}
	s := mcppkg.NewServer(g, mockRebuild(g), mockBuildGraph(), mockBuildBaseline(), "dev", mcppkg.ServerOptions{ToolSet: mcppkg.ToolSetReadOnly})
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"term": "Run"}
	result, err := s.GetTool("gograph_query").Handler(context.Background(), req)
	if err != nil || result.IsError {
		t.Fatalf("read-only query: %+v %v", result, err)
	}
	after, err := os.ReadFile(log)
	if err != nil || !bytes.Equal(old, after) {
		t.Fatalf("session log changed: %q, err=%v", after, err)
	}
	if _, err := os.Stat(active); err != nil {
		t.Fatalf("active marker removed: %v", err)
	}
	// Show the fixture really is abandoned, rather than merely active.
	expired, err := session.ExpireAbandonedSessionsAt(g.Root, "")
	if err != nil || len(expired) != 1 || expired[0].ID != id {
		t.Fatalf("session not demonstrably abandoned: %+v %v", expired, err)
	}
}
