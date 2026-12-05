package mcp_test

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	mcppkg "github.com/ozgurcd/gograph/internal/mcp"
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
