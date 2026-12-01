package biz

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestScrubTelemetryMessage_UTF8ByteCapAndRunes(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{name: "220 CJK chars (660 bytes)", in: strings.Repeat("错", 220)},
		{name: "300 ASCII chars", in: strings.Repeat("a", 300)},
		{name: "150 4-byte emoji (600 bytes)", in: strings.Repeat("🔥", 150)},
		{name: "mixed ASCII and CJK crossing 500-byte boundary", in: strings.Repeat("ab中", 120)},
		{name: "invalid UTF-8 bytes", in: "prefix \xff\xfe " + strings.Repeat("字", 200)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubTelemetryMessage(tc.in)
			require.True(t, utf8.ValidString(got), "output must be valid UTF-8")
			require.LessOrEqual(t, len(got), 500, "output byte length must be <= 500 (below Ent MaxLen 512)")
			require.LessOrEqual(t, utf8.RuneCountInString(got), KikiTelemetryMaxMessageRunes, "output rune count must be <= 240")
			require.NotEmpty(t, got)
		})
	}
}

func TestScrubTelemetryMessage_SecretsAndUNCPathsAndIdempotency(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		forbidden []string
		mustHave  string
	}{
		{
			name:      "Authorization Basic and standalone Basic",
			in:        "header Authorization: Basic dXNlcjpwYXNz and Basic YW5vdGhlcjpwdw==",
			forbidden: []string{"dXNlcjpwYXNz", "YW5vdGhlcjpwdw=="},
			mustHave:  "[REDACTED]",
		},
		{
			name:      "Authorization Token and standalone Token including short and quoted values",
			in:        `Authorization: Token xyz and Authorization: Token "a b\"c" and Authorization: Token ghp_secret123456 and Token my_custom_token_99`,
			forbidden: []string{"xyz", `a b\"c`, "ghp_secret123456", "my_custom_token_99"},
			mustHave:  "[REDACTED]",
		},
		{
			name:      "JWT token",
			in:        "expired jwt eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U during refresh",
			forbidden: []string{"eyJhbGciOi", "dozjgNryP4J3jVmNHl0w5N"},
			mustHave:  "during refresh",
		},
		{
			name:      "multi-line PEM private key preserves trailing context",
			in:        "load failed: -----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIPayloadSecretLine1\nLine2Secret\n-----END EC PRIVATE KEY----- code=401",
			forbidden: []string{"BEGIN EC PRIVATE KEY", "MHcCAQEEIPayloadSecretLine1", "Line2Secret", "END EC PRIVATE KEY"},
			mustHave:  "code=401",
		},
		{
			name:      "truncated PEM private key without END marker",
			in:        "parse error -----BEGIN PRIVATE KEY-----\nMIIEvAIBADANBgkqhkiG9w0BAQEFAASCBKYwggSiAgEAAoIBAQC",
			forbidden: []string{"BEGIN PRIVATE KEY", "MIIEvAIBADANBgkqhki"},
			mustHave:  "parse error",
		},
		{
			name:      "credential assignments key=val JSON style escaped quotes and Unicode fold",
			in:        `password=supersecret passwd=hunter2 secret="my top secret" api_key: sk-abcdef123456 token='tok_xyz' {"password": "abc\"def"} pa` + "\u017f\u017f" + `word=longspass api_` + "\u212a" + `ey=kelvinkey`,
			forbidden: []string{"supersecret", "hunter2", "my top secret", "sk-abcdef123456", "tok_xyz", "abc", "def", "longspass", "kelvinkey"},
			mustHave:  "[REDACTED]",
		},
		{
			name:      "provider keys AWS GitHub Slack Google",
			in:        "keys AKIAIOSFODNN7EXAMPLE ghp_12345678901234567890123456 github_pat_123456789012345678901234 xoxb-1234567890-abcdef AIzaSyD-1234567890abcdef1234567",
			forbidden: []string{"AKIAIOSFODNN7EXAMPLE", "ghp_12345678901234567890123456", "github_pat_123456789012345678901234", "xoxb-1234567890-abcdef", "AIzaSyD-1234567890abcdef1234567"},
			mustHave:  "[REDACTED_KEY]",
		},
		{
			name:      "Windows UNC paths quoted unquoted parenthesized multi-word and double-slash drive",
			in:        `open \\fileserver\lab\secret.docx and "\\fileserver\My Lab\report final.docx" and \\fileserver\client(Alice)\notes.txt and \\fileserver\Customer Success Team\my project notes.docx and "C://Users/Alice/private.txt": failed`,
			forbidden: []string{`\\fileserver`, "secret.docx", "My Lab", "report final.docx", "client(Alice)", "notes.txt", "Customer Success Team", "my project notes.docx", "Alice", "private.txt"},
			mustHave:  `open <path> and "<path>" and <path> and <path> and "<path>": failed`,
		},
		{
			name:      "file URL and credentialed proxy or password-only Redis URL",
			in:        "failed file:///C:/Users/alice/secret.txt via https://alice:hunter2@proxy.internal:8080/v1 and redis://:redispass99@127.0.0.1:6379/0 and https://ghp_tok123@git.internal/repo",
			forbidden: []string{"alice", "secret.txt", "hunter2", "proxy.internal", "redispass99", "ghp_tok123", "git.internal"},
			mustHave:  "<path>",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubTelemetryMessage(tc.in)
			for _, f := range tc.forbidden {
				require.NotContains(t, got, f, "scrubbed=%q", got)
			}
			require.Contains(t, got, tc.mustHave)
			// Defense-in-depth read scrubbing relies on strict idempotency.
			require.Equal(t, got, ScrubTelemetryMessage(got), "ScrubTelemetryMessage must be idempotent")
		})
	}
}

func TestSanitizeTelemetryStructuredIdentifiers(t *testing.T) {
	// Valid shapes preserved.
	require.Equal(t, "0.7.0", sanitizeTelemetryVersion("0.7.0"))
	require.Equal(t, "0.6.2-lab.1", sanitizeTelemetryVersion("0.6.2-lab.1"))
	require.Equal(t, "v1.2.3-rc.1+build.9", sanitizeTelemetryVersion("v1.2.3-rc.1+build.9"))
	require.Equal(t, "unknown", sanitizeTelemetryVersion("UNKNOWN"))

	require.Equal(t, "api_error", sanitizeTelemetryEventName("api_error"))
	require.Equal(t, "tool.exec-1", sanitizeTelemetryEventName("tool.exec-1"))

	require.Equal(t, "upstream_502", sanitizeTelemetryErrorCode("upstream_502"))
	require.Equal(t, "502", sanitizeTelemetryErrorCode("502"))
	require.Equal(t, "storage.corrupted", sanitizeTelemetryErrorCode("storage.corrupted"))

	require.Equal(t, "plugin__kiki_office__office_view", sanitizeTelemetryToolName("plugin__kiki_office__office_view"))
	require.Equal(t, "file.lineRange", sanitizeTelemetryToolName("file.lineRange"))

	require.Equal(t, "gemini-4-neon", sanitizeTelemetryModelID("gemini-4-neon"))
	require.Equal(t, "axon-message/gemini-4-neon", sanitizeTelemetryModelID("axon-message/gemini-4-neon"))
	require.Equal(t, "magpie-cloud/devin/swe-2.1", sanitizeTelemetryModelID("magpie-cloud/devin/swe-2.1"))
	require.Equal(t, "deepseek/deepseek-r1:free", sanitizeTelemetryModelID("deepseek/deepseek-r1:free"))

	// Invalid / broad / secret shapes rejected.
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.abcdef1234"
	for _, bad := range []string{"sk-secret123456", "not-a-version", "0.7.0/extra", "0.7.0:bad", jwt} {
		require.Empty(t, sanitizeTelemetryVersion(bad), "version=%q", bad)
	}
	for _, bad := range []string{"api/error", "api:error", "api+error", "api error", "1leading_digit", "sk-secret123456", jwt, "AKIAIOSFODNN7EXAMPLE"} {
		require.Empty(t, sanitizeTelemetryEventName(bad), "event=%q", bad)
		require.Empty(t, sanitizeTelemetryToolName(bad), "tool=%q", bad)
	}
	for _, bad := range []string{"err/path", "err:colon", "err+plus", "err space", "password=abc", "sk-secret123456", jwt, "AKIAIOSFODNN7EXAMPLE", "ghp_12345678901234567890123456"} {
		require.Empty(t, sanitizeTelemetryErrorCode(bad), "error_code=%q", bad)
	}
	for _, bad := range []string{"/Users/bob/secret", `C:\Users\bob\a`, "C:/Users/bob/a", "https://a/b", "a/b/c/d/e", "model+plus", "alice@zju.edu.cn", "sk-secret123456", jwt, "AKIAIOSFODNN7EXAMPLE", "password:synthetic", "token:synthetic", "authorization:synthetic", "api_key:synthetic", "secret:synthetic"} {
		require.Empty(t, sanitizeTelemetryModelID(bad), "model_id=%q", bad)
	}

	// Overlength identifiers must be rejected (never truncated into invalid trailing '/' or '.').
	overlengthModel := strings.Repeat("a", 127) + "/tail"
	require.Empty(t, sanitizeTelemetryModelID(overlengthModel))
	overlengthVersion := "0.7.0-" + strings.Repeat("b", 57) + ".1"
	require.Empty(t, sanitizeTelemetryVersion(overlengthVersion))
	require.Empty(t, sanitizeTelemetryEventName(strings.Repeat("e", 129)))
	require.Empty(t, sanitizeTelemetryErrorCode(strings.Repeat("c", 129)))
	require.Empty(t, sanitizeTelemetryToolName(strings.Repeat("t", 129)))
}

func TestHasUnicodeASCIIFold_ExhaustiveUnicodeProof(t *testing.T) {
	// Prove U+017F and U+212A are the ONLY non-ASCII runes whose simple case folding
	// visits any ASCII letter.
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		foldedToASCII := false
		for cur := unicode.SimpleFold(r); cur != r; cur = unicode.SimpleFold(cur) {
			if cur < 0x80 {
				foldedToASCII = true
				break
			}
		}
		if foldedToASCII {
			require.True(t, hasUnicodeASCIIFold(string(r)), "non-ASCII rune %U folds to ASCII and must be covered by hasUnicodeASCIIFold", r)
		}
	}
}

func BenchmarkScrubTelemetryMessage_50EventsNearLimitNoMatch(b *testing.B) {
	// 50 events totaling ~61 KiB of ordinary prose that exercises prefilter-like
	// punctuation/words (URLs, colons, dashes, slashes, "tokens", "basic", "keyboard")
	// without actual credentials.
	msg := "Request to https://api.example.com/v1/chat/completions returned 502/503 (application/json): " +
		"basic retry budget exhausted after max_tokens=4096; keyboard_shortcut-handler reported latency=1234ms; " +
		strings.Repeat("ordinary-error-context_segment/item:ok ", 26)
	b.ResetTimer()
	for b.Loop() {
		for i := 0; i < 50; i++ {
			_ = ScrubTelemetryMessage(msg)
		}
	}
}

func BenchmarkScrubTelemetryMessage_50EventsRealistic(b *testing.B) {
	samples := []string{
		`upstream 502 bad gateway while streaming response from model provider`,
		`tool_call failed reading C:\Users\alice\docs\paper.pdf: permission denied`,
		`compaction failed: context window exceeded 200000 tokens`,
		`request timed out after 30000ms (retryable=true)`,
		`请求失败：` + strings.Repeat("模型返回超时", 35),
	}
	b.ResetTimer()
	for b.Loop() {
		for i := 0; i < 50; i++ {
			_ = ScrubTelemetryMessage(samples[i%len(samples)])
		}
	}
}

func BenchmarkScrubTelemetryMessage_50EventsAdversarial(b *testing.B) {
	sample := `Authorization: Basic dXNlcjpwYXNz eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.abcdef1234 -----BEGIN PRIVATE KEY----- MIIEvA -----END PRIVATE KEY----- password=supersecret \\fileserver\lab\secret.docx ` + strings.Repeat("中", 220)
	b.ResetTimer()
	for b.Loop() {
		for i := 0; i < 50; i++ {
			_ = ScrubTelemetryMessage(sample)
		}
	}
}
