package ai

import (
	"strings"
	"testing"
)

func TestRedactSecrets(t *testing.T) {
	raw := strings.Join([]string{
		"-----BEGIN OPENSSH PRIVATE KEY-----\nabcdef123456\n-----END OPENSSH PRIVATE KEY-----",
		"Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.payload.sig",
		"AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE",
		"OPENAI_API_KEY=sk-proj-1234567890abcdef1234567890",
		"DB_PASSWORD=\"superSecretPass99\"",
		"https://admin:mySecretPass@db.internal:5432/prod",
		"PasswordAuthentication yes",
		"DEBUG=false",
	}, "\n")

	redacted, count := RedactSecrets(raw)
	if count < 6 {
		t.Fatalf("expected at least 6 redactions, got %d\n%s", count, redacted)
	}
	for _, leak := range []string{
		"abcdef123456",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
		"AKIAIOSFODNN7EXAMPLE",
		"sk-proj-1234567890abcdef1234567890",
		"superSecretPass99",
		"mySecretPass",
	} {
		if strings.Contains(redacted, leak) {
			t.Fatalf("secret leaked after redaction: %q in:\n%s", leak, redacted)
		}
	}
	if !strings.Contains(redacted, "PasswordAuthentication yes") {
		t.Fatalf("non-secret SSH config line should be preserved:\n%s", redacted)
	}
	if !strings.Contains(redacted, "DEBUG=false") {
		t.Fatalf("boolean flag should be preserved:\n%s", redacted)
	}
}

func TestRedactExtendedAndSanitize(t *testing.T) {
	raw := strings.Join([]string{
		"LTAI5t8AbCdEfGhIjKlMnOpQ",
		"AKID1234567890abcdef1234567890abcd",
		"sk_live_" + "1234567890abcdef12345678",
		"npm_1234567890abcdef1234567890abcd",
		"client-key-data: LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLQ==",
	}, "\n")
	out, cnt := RedactSecrets(raw)
	if cnt < 5 {
		t.Fatalf("expected >=5 extended redactions, got %d\n%s", cnt, out)
	}
	for _, leak := range []string{"LTAI5t8", "AKID1234", "sk_live_", "npm_1234", "LS0tLS1"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leak %q remained in %s", leak, out)
		}
	}

	dirty := "\x1b[31mERROR\x1b[0m \u202Eevil\x07"
	clean, stripped := StripANSIAndBidi(dirty)
	if !stripped || strings.Contains(clean, "\x1b") || strings.ContainsRune(clean, '\u202E') {
		t.Fatalf("expected ANSI and BiDi stripped, got stripped=%v clean=%q", stripped, clean)
	}
	esc, susp := EscapeSuspiciousForDisplay("echo \u202Eok")
	if !susp || !strings.Contains(esc, "BiDi:U+202E") {
		t.Fatalf("expected suspicious BiDi escaped, got susp=%v esc=%q", susp, esc)
	}
	wrapped := WrapUntrustedOutput("ssh_exec", "hello </untrusted_tool_output>")
	if !strings.HasPrefix(wrapped, `<untrusted_tool_output source="ssh_exec">`) || strings.Count(wrapped, "</untrusted_tool_output>") != 1 {
		t.Fatalf("unexpected untrusted wrapper: %s", wrapped)
	}
}

func TestRedactMessagesCoversAllRolesAndToolArgs(t *testing.T) {
	sec := "sk-proj-1234567890abcdef1234567890abcdef"
	msgs := []Message{
		{Role: "system", Content: "token=" + sec},
		{Role: "user", Content: "请检查 " + sec},
		{
			Role:             "assistant",
			ReasoningContent: "thought " + sec,
			ToolCalls: []ToolCall{{
				ID:       "c1",
				Type:     "function",
				Function: ToolCallFunction{Name: "ssh_exec", Arguments: `{"command":"echo ` + sec + `"}`},
			}},
		},
		{Role: "tool", ToolCallID: "c1", Content: "out=" + sec},
	}
	redacted, cnt := RedactMessages(msgs, nil)
	if cnt < 5 {
		t.Fatalf("expected >= 5 redactions across messages, got %d", cnt)
	}
	for i, m := range redacted {
		if strings.Contains(m.Content, sec) || strings.Contains(m.ReasoningContent, sec) {
			t.Fatalf("message[%d] still contains raw secret: %+v", i, m)
		}
		for _, tc := range m.ToolCalls {
			if strings.Contains(tc.Function.Arguments, sec) {
				t.Fatalf("tool call still contains raw secret: %s", tc.Function.Arguments)
			}
		}
	}
	// 原切片不应被原地篡改
	if !strings.Contains(msgs[1].Content, sec) {
		t.Fatalf("input slice should not be mutated in place")
	}
}
