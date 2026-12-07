package rpcserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	core "github.com/afterlune/luneCore"
	"github.com/afterlune/luneCore/model"
)

func TestDirectMCPToolRPCs(t *testing.T) {
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpcReq struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&rpcReq); err != nil {
			t.Errorf("decode MCP request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeResult := func(result any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpcReq.ID, "result": result})
		}
		switch rpcReq.Method {
		case "initialize":
			writeResult(map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "docs-mcp", "version": "1.0"},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			writeResult(map[string]any{
				"tools": []any{
					map[string]any{
						"name":        "echo_note",
						"description": "Echo a note from docs MCP",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"text": map[string]any{"type": "string"},
							},
						},
					},
				},
			})
		case "tools/call":
			args, _ := rpcReq.Params["arguments"].(map[string]any)
			text, _ := args["text"].(string)
			writeResult(map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "echo:" + text}},
			})
		default:
			t.Errorf("unexpected MCP method %q", rpcReq.Method)
		}
	}))
	t.Cleanup(mcpServer.Close)

	projectCfg := core.DefaultProjectConfig()
	projectCfg.Models = model.Config{
		Providers:      map[string]model.ProviderConfig{"fixture": {Protocol: "responses"}},
		Profiles:       map[string]model.ModelProfile{"fixture": {Provider: "fixture", Model: "fixture-model"}},
		DefaultProfile: "fixture",
	}
	projectCfg.MCPServers = map[string]core.MCPServerConfig{
		"docs": {Transport: core.MCPTransportStreamableHTTP, URL: mcpServer.URL},
	}

	runtimeCore, err := core.New(core.Config{
		Workspace:      t.TempDir(),
		StateDir:       t.TempDir(),
		Memory:         core.MemoryConfig{Disabled: true},
		ProjectConfig:  &projectCfg,
		ModelProviders: map[string]model.Provider{"fixture": &rpcBarrierProvider{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtimeCore.Shutdown(context.Background()) })

	service, err := New(runtimeCore, "ext-token")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(service)
	t.Cleanup(server.Close)
	client := dialTestRPC(t, server.URL, "ext-token", server.Certificate())
	t.Cleanup(client.close)

	var hello struct {
		Capabilities []string `json:"capabilities"`
	}
	decodeResult(t, client.call(t, "runtime.hello", map[string]any{}), &hello)
	if !slices.Contains(hello.Capabilities, "mcp.directTools") {
		t.Fatalf("capabilities missing mcp.directTools: %v", hello.Capabilities)
	}

	var enabled map[string]bool
	decodeResult(t, client.call(t, "mcp.enable", map[string]any{"serverName": "docs"}), &enabled)
	if !enabled["enabled"] {
		t.Fatal("mcp.enable failed")
	}

	var tools []core.MCPToolInfo
	decodeResult(t, client.call(t, "mcp.listTools", map[string]any{"serverName": "docs"}), &tools)
	if len(tools) != 1 || tools[0].ServerName != "docs" || !strings.Contains(tools[0].Name, "echo_note") {
		t.Fatalf("mcp.listTools = %#v", tools)
	}

	var callResult core.MCPToolCallResult
	decodeResult(t, client.call(t, "mcp.callTool", map[string]any{
		"name":      tools[0].Name,
		"arguments": map[string]any{"text": "hello-moonfei"},
	}), &callResult)
	if callResult.Failed || !strings.Contains(callResult.Output, "echo:hello-moonfei") {
		t.Fatalf("mcp.callTool = %#v", callResult)
	}

	builtinReply := client.call(t, "mcp.callTool", map[string]any{
		"name":      "read_file",
		"arguments": map[string]any{"path": "README.md"},
	})
	if builtinReply.Error == nil {
		t.Fatalf("expected error calling non-MCP built-in tool via mcp.callTool, got %s", builtinReply.Result)
	}
}
