package aimcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestMCPServerAuthListCallAndClose(t *testing.T) {
	tools := []ToolSpec{
		{
			Name:        "ping_host",
			Description: "test tool",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`),
		},
	}
	srv := NewServer("secret-token-123", tools, func(_ context.Context, name string, args json.RawMessage) (string, bool) {
		return "handled:" + name + ":" + strings.TrimSpace(string(args)), false
	})
	addr, err := srv.Start(0)
	if err != nil {
		t.Fatalf("start mcp server: %v", err)
	}
	defer srv.Close()

	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("expected loopback bind, got %q", addr)
	}

	// 1. 无效或缺失 Token 必须返回 401
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("unauth request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. 合法 Token 通过 Client 拉取 tools/list 与 tools/call
	cfg := ServerConfig{
		ID:      "local",
		Name:    "serval",
		Kind:    "http",
		URL:     "http://" + addr + "/mcp",
		Headers: map[string]string{"Authorization": "Bearer secret-token-123"},
		Enabled: true,
	}
	listed, err := ListTools(context.Background(), cfg)
	if err != nil || len(listed) != 1 || listed[0].Name != "ping_host" {
		t.Fatalf("unexpected tools/list: %+v err=%v", listed, err)
	}

	out, isErr := CallTool(context.Background(), cfg, "ping_host", json.RawMessage(`{"msg":"ok"}`))
	if isErr || out != `handled:ping_host:{"msg":"ok"}` {
		t.Fatalf("unexpected tools/call: isErr=%v out=%q", isErr, out)
	}
}

func TestMCPProtocolNegotiationAndStructuredContent(t *testing.T) {
	srv := NewServer("tok", nil, func(_ context.Context, name string, _ json.RawMessage) (string, bool) {
		if name == "json_tool" {
			return `{"ok":true,"n":3}`, false
		}
		return "plain text", false
	})
	srv.Version = "9.9.9"
	addr, err := srv.Start(0)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer srv.Close()

	post := func(body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}

	init := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	result, _ := init["result"].(map[string]any)
	if result == nil || result["protocolVersion"] != "2025-06-18" {
		t.Fatalf("应回显客户端支持的协议版本，got %v", init)
	}
	if si, _ := result["serverInfo"].(map[string]any); si == nil || si["version"] != "9.9.9" {
		t.Fatalf("serverInfo.version 应使用配置的版本，got %v", result["serverInfo"])
	}

	call := post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"json_tool","arguments":{}}}`)
	cres, _ := call["result"].(map[string]any)
	sc, _ := cres["structuredContent"].(map[string]any)
	if sc == nil || sc["ok"] != true {
		t.Fatalf("JSON 文本结果应同步 structuredContent，got %v", cres)
	}

	call2 := post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"plain_tool","arguments":{}}}`)
	cres2, _ := call2["result"].(map[string]any)
	if _, has := cres2["structuredContent"]; has {
		t.Fatalf("纯文本结果不应填 structuredContent，got %v", cres2)
	}
}
