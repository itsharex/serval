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
