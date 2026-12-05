package ai

import (
	"regexp"
	"strings"
)

var (
	rePEMPrivateKey   = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	rePGPPrivateKey   = regexp.MustCompile(`(?s)-----BEGIN PGP PRIVATE KEY BLOCK-----.*?-----END PGP PRIVATE KEY BLOCK-----`)
	reAWSAccessKey    = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	reAliyunAccessKey = regexp.MustCompile(`\bLTAI[A-Za-z0-9]{12,24}\b`)
	reTencentKey      = regexp.MustCompile(`\bAKID[A-Za-z0-9]{20,40}\b`)
	reAnthropicKey    = regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`)
	reOpenAIKey       = regexp.MustCompile(`\bsk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{20,}\b`)
	reStripeKey       = regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,}\b`)
	reGitHubToken     = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`)
	reGitLabToken     = regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`)
	reNpmToken        = regexp.MustCompile(`\bnpm_[A-Za-z0-9]{20,}\b`)
	rePyPIToken       = regexp.MustCompile(`\bpypi-[A-Za-z0-9_-]{20,}\b`)
	reHFToken         = regexp.MustCompile(`\bhf_[A-Za-z0-9]{20,}\b`)
	reSlackToken      = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)
	reGoogleAPIKey    = regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)
	reJWT             = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	reAuthHeader      = regexp.MustCompile(`(?i)\b(Authorization\s*:\s*(?:Bearer|Basic|Token)\s+)([^\s"';]+)`)
	reURLCreds        = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)([^/\s@]{3,})(@)`)
	reKubeCertData    = regexp.MustCompile(`(?im)^(\s*(?:client-key-data|client-certificate-data|token)\s*:\s*)(\S+)$`)
	reJSONPrivKey     = regexp.MustCompile(`(?i)("(?:private_key|client_secret|secret_key|access_token|refresh_token)"\s*:\s*")([^"\r\n]{8,})(")`)
	reNetrcPass       = regexp.MustCompile(`(?im)(\bmachine\s+\S+.*?\bpassword\s+)(\S+)`)
	reSensitiveKV     = regexp.MustCompile(`(?im)\b([A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|API_KEY|APIKEY|ACCESS_KEY|SECRET_KEY|ACCESS_TOKEN|AUTH_TOKEN|REFRESH_TOKEN|PRIVATE_KEY|JWT_SECRET|DB_PASS|REDIS_PASS)[A-Z0-9_]*)\s*([=:])\s*("([^"\r\n]{6,})"|'([^'\r\n]{6,})'|([^\s"'#;,\r\n]{6,}))`)
)

func isIgnoredSecretValue(v string) bool {
	low := strings.ToLower(strings.TrimSpace(v))
	if low == "" || strings.Contains(low, "已脱敏") || strings.Contains(low, "***") {
		return true
	}
	// 仅跳过 $ENV_VAR / ${ENV_VAR} 变量引用，不跳过 $2a$ / $6$ 等密码哈希。
	if strings.HasPrefix(low, "${") || (strings.HasPrefix(low, "$") && len(low) > 1 && ((low[1] >= 'a' && low[1] <= 'z') || low[1] == '_')) {
		return true
	}
	switch low {
	case "true", "false", "yes", "no", "none", "null", "undefined", "empty", "changeme", "<redacted>":
		return true
	}
	return false
}

// RedactSecrets 对发送给模型的文本执行常见私钥、API Token、URL 凭据与敏感键值对脱敏。
// 返回脱敏后的文本以及替换次数。
func RedactSecrets(s string) (string, int) {
	return RedactSecretsWithCustom(s, nil)
}

// RedactSecretsWithCustom 在内置规则基础上额外应用用户自定义的脱敏正则表达式。
func RedactSecretsWithCustom(s string, customPatterns []*regexp.Regexp) (string, int) {
	if s == "" {
		return "", 0
	}
	count := 0
	replaceAll := func(re *regexp.Regexp, src, repl string) string {
		return re.ReplaceAllStringFunc(src, func(_ string) string {
			count++
			return repl
		})
	}

	out := replaceAll(rePEMPrivateKey, s, "[已脱敏:PRIVATE_KEY]")
	out = replaceAll(rePGPPrivateKey, out, "[已脱敏:PGP_KEY]")
	out = replaceAll(reAWSAccessKey, out, "[已脱敏:AWS_KEY]")
	out = replaceAll(reAliyunAccessKey, out, "[已脱敏:ALIYUN_KEY]")
	out = replaceAll(reTencentKey, out, "[已脱敏:TENCENT_KEY]")
	out = replaceAll(reAnthropicKey, out, "[已脱敏:API_KEY]")
	out = replaceAll(reOpenAIKey, out, "[已脱敏:API_KEY]")
	out = replaceAll(reStripeKey, out, "[已脱敏:STRIPE_KEY]")
	out = replaceAll(reGitHubToken, out, "[已脱敏:GH_TOKEN]")
	out = replaceAll(reGitLabToken, out, "[已脱敏:GL_TOKEN]")
	out = replaceAll(reNpmToken, out, "[已脱敏:NPM_TOKEN]")
	out = replaceAll(rePyPIToken, out, "[已脱敏:PYPI_TOKEN]")
	out = replaceAll(reHFToken, out, "[已脱敏:HF_TOKEN]")
	out = replaceAll(reSlackToken, out, "[已脱敏:SLACK_TOKEN]")
	out = replaceAll(reGoogleAPIKey, out, "[已脱敏:GOOGLE_KEY]")
	out = replaceAll(reJWT, out, "[已脱敏:JWT]")

	out = reAuthHeader.ReplaceAllStringFunc(out, func(m string) string {
		sub := reAuthHeader.FindStringSubmatch(m)
		if len(sub) != 3 || isIgnoredSecretValue(sub[2]) {
			return m
		}
		count++
		return sub[1] + "[已脱敏]"
	})

	out = reURLCreds.ReplaceAllStringFunc(out, func(m string) string {
		sub := reURLCreds.FindStringSubmatch(m)
		if len(sub) != 4 || isIgnoredSecretValue(sub[2]) {
			return m
		}
		count++
		return sub[1] + "[已脱敏]" + sub[3]
	})

	out = reKubeCertData.ReplaceAllStringFunc(out, func(m string) string {
		sub := reKubeCertData.FindStringSubmatch(m)
		if len(sub) != 3 || isIgnoredSecretValue(sub[2]) {
			return m
		}
		count++
		return sub[1] + "[已脱敏]"
	})

	out = reJSONPrivKey.ReplaceAllStringFunc(out, func(m string) string {
		sub := reJSONPrivKey.FindStringSubmatch(m)
		if len(sub) != 4 || isIgnoredSecretValue(sub[2]) {
			return m
		}
		count++
		return sub[1] + "[已脱敏]" + sub[3]
	})

	out = reNetrcPass.ReplaceAllStringFunc(out, func(m string) string {
		sub := reNetrcPass.FindStringSubmatch(m)
		if len(sub) != 3 || isIgnoredSecretValue(sub[2]) {
			return m
		}
		count++
		return sub[1] + "[已脱敏]"
	})

	out = reSensitiveKV.ReplaceAllStringFunc(out, func(m string) string {
		sub := reSensitiveKV.FindStringSubmatch(m)
		if len(sub) < 7 {
			return m
		}
		key, sep := sub[1], sub[2]
		val := sub[4]
		quote := `"`
		if val == "" {
			val = sub[5]
			quote = `'`
		}
		if val == "" {
			val = sub[6]
			quote = ""
		}
		if isIgnoredSecretValue(val) {
			return m
		}
		count++
		return key + sep + quote + "[已脱敏]" + quote
	})

	for _, re := range customPatterns {
		if re == nil {
			continue
		}
		out = replaceAll(re, out, "[已脱敏:自定义]")
	}

	return out, count
}

// RedactMessagesWithFunc 使用自定义脱敏函数对消息切片做深拷贝脱敏（覆盖正文、推理与工具参数）。
func RedactMessagesWithFunc(msgs []Message, fn func(string) (string, int)) ([]Message, int) {
	if fn == nil || len(msgs) == 0 {
		return msgs, 0
	}
	total := 0
	out := make([]Message, len(msgs))
	for i, m := range msgs {
		if m.Content != "" {
			c, n := fn(m.Content)
			m.Content = c
			total += n
		}
		if m.ReasoningContent != "" {
			r, n := fn(m.ReasoningContent)
			m.ReasoningContent = r
			total += n
		}
		if len(m.ToolCalls) > 0 {
			tcs := make([]ToolCall, len(m.ToolCalls))
			copy(tcs, m.ToolCalls)
			for j := range tcs {
				if tcs[j].Function.Arguments != "" {
					a, n := fn(tcs[j].Function.Arguments)
					tcs[j].Function.Arguments = a
					total += n
				}
			}
			m.ToolCalls = tcs
		}
		out[i] = m
	}
	return out, total
}

// RedactMessages 使用内置与自定义正则对整组消息做统一出站脱敏。
func RedactMessages(msgs []Message, customPatterns []*regexp.Regexp) ([]Message, int) {
	return RedactMessagesWithFunc(msgs, func(s string) (string, int) {
		return RedactSecretsWithCustom(s, customPatterns)
	})
}
