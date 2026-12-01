package biz

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/kikitelemetryevent"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

const (
	KikiTelemetryMaxEventsPerBatch = 100
	KikiTelemetryMaxMessageRunes   = 240
	KikiTelemetryMaxMessageBytes   = 500
	KikiTelemetryDefaultMaxRows    = 50000
)

var (
	ErrInvalidTelemetryPayload = errors.New("invalid telemetry payload")

	allowedTelemetryCategories = map[string]struct{}{
		"llm":        {},
		"api":        {},
		"tool":       {},
		"http":       {},
		"plugin":     {},
		"ui":         {},
		"uncaught":   {},
		"unexpected": {},
		"compaction": {},
		"turn":       {},
		"telemetry":  {},
	}

	telemetryPEMKeyRe          = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*KEY(?: BLOCK)?-----|$)`)
	telemetryKnownKeyRe        = regexp.MustCompile(`\b(?:sk|ah|tvly|exa)[-_][A-Za-z0-9._-]{6,}\b|\baxinv_[A-Za-z0-9_-]{8,}\b|\b(?:AKIA|ASIA|ABIA|ACCA)[0-9A-Z]{16}\b|\b(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})\b|\bxox[baprs]-[A-Za-z0-9-]{10,}\b|\bAIza[0-9A-Za-z_-]{20,}\b`)
	telemetryGenericKeyRe      = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9]{1,11}[-_][A-Za-z0-9]{24,}\b`)
	telemetryHex64Re           = regexp.MustCompile(`\b[0-9a-fA-F]{64}\b`)
	telemetryJWTRe             = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_=-]*`)
	telemetryAuthHeaderRe      = regexp.MustCompile(`(?i)\bAuthorization["']?\s*[:=]\s*(?:"(?:\\.|[^"\\\r\n])*"|'(?:\\.|[^'\\\r\n])*'|(?:Bearer|Basic|Token|Digest)\s+(?:"(?:\\.|[^"\\\r\n])*"|'(?:\\.|[^'\\\r\n])*'|[^\s"',;}{]+)|[^\s"',;}{]+)`)
	telemetryAuthSchemeRe      = regexp.MustCompile(`(?i)\b(Bearer|Basic|Token)\s+[A-Za-z0-9._~+/=-]{6,}`)
	telemetrySecretAssignRe    = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|auth[_-]?token|refresh[_-]?token|id[_-]?token|client[_-]?secret|secret[_-]?key|secret|password|passwd|token)(["']?)\s*([:=])\s*(?:"(?:\\.|[^"\\\r\n])*"|'(?:\\.|[^'\\\r\n])*'|[^\s"',;}{]+)`)
	telemetryEmailRe           = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	telemetrySubURLRe          = regexp.MustCompile(`(?i)https?://[^\s"'<>]*/api/sub/[^\s"'<>]+`)
	telemetryTokenURLRe        = regexp.MustCompile(`(?i)https?://[^\s"'<>]*[?&](?:token|key|api_key|apikey|secret|auth|sig|signature|password|passwd)=[^\s"'<>]+`)
	telemetryCredURLRe         = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://(?:[^\s/@"'<>]+(?::[^\s/@"'<>]*)?|:[^\s/@"'<>]+)@[^\s"'<>]+`)
	telemetryFileURLRe         = regexp.MustCompile(`(?i)\bfile://[^\s"'<>|]+`)
	telemetryDQuotedUNCPathRe  = regexp.MustCompile(`"\\\\[^"\r\n]+"`)
	telemetrySQuotedUNCPathRe  = regexp.MustCompile(`'\\\\[^'\r\n]+'`)
	telemetryUNCPathRe         = regexp.MustCompile("\\\\\\\\[^\\s\"'`<>|\\\\]+\\\\(?:(?:[^\\s.\"'`<>|\\\\]+(?: [^\\s.\"'`<>|\\\\]+){1,4}|[^\\s\"'`<>|\\\\]+)\\\\)*(?:[^\\s.\"'`<>|\\\\]+(?: [^\\s.\"'`<>|\\\\]+){1,4}\\.[A-Za-z0-9]{1,8}|[^\\s\"'`<>|\\\\]+)?")
	telemetryDQuotedWinPathRe  = regexp.MustCompile(`(?i)"[A-Z]:[\\/][^"\r\n]+"`)
	telemetrySQuotedWinPathRe  = regexp.MustCompile(`(?i)'[A-Z]:[\\/][^'\r\n]+'`)
	telemetryDQuotedPosixPathRe = regexp.MustCompile(`"/(?:Users|home|mnt|opt|var|tmp|etc|root|Volumes|private|proc|srv|run|Library|Applications|System|data|workspace)(?:/[^"\r\n]*)?"`)
	telemetrySQuotedPosixPathRe = regexp.MustCompile(`'/(?:Users|home|mnt|opt|var|tmp|etc|root|Volumes|private|proc|srv|run|Library|Applications|System|data|workspace)(?:/[^'\r\n]*)?'`)
	// Unquoted Windows paths (both backslash and forward-slash forms), including
	// multi-word directory/user segments (e.g. `C:\Users\Alex Smith\Documents\notes.txt`,
	// `D:/My Files/secret.pdf`) and bare home dirs (`C:\Users\Alex Smith`) without
	// leaving trailing personal names.
	telemetryWinBackslashPathRe = regexp.MustCompile(`(?i)\b[A-Z]:\\(?:(?:[^\s\\/:*?"<>|=;,()\[\]]+|[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,4})\\)*(?:[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,3}\.[A-Za-z0-9]{1,8}|[^\s.\\/:*?"<>|=;,()\[\]]+ (?-i:[A-Z])[A-Za-z0-9._-]+|[^\s\\/:*?"<>|=;,()\[\]]+)?`)
	telemetryWinSlashPathRe     = regexp.MustCompile(`(?i)\b[A-Z]:/+(?:(?:[^\s\\/:*?"<>|=;,()\[\]]+|[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,4})/+)*(?:[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,3}\.[A-Za-z0-9]{1,8}|[^\s.\\/:*?"<>|=;,()\[\]]+ (?-i:[A-Z])[A-Za-z0-9._-]+|[^\s\\/:*?"<>|=;,()\[\]]+)?`)
	// Unquoted POSIX filesystem paths starting at token boundary (so HTTP URLs are unaffected),
	// covering /Users, /home, /mnt, /opt, /var, /tmp, /etc, /root, etc., including
	// space-containing user/folder segments.
	telemetryPosixPathRe = regexp.MustCompile(`(^|[\s(\[=,:])/(?:Users|home|mnt|opt|var|tmp|etc|root|Volumes|private|proc|srv|run|Library|Applications|System|data|workspace)(?:/(?:(?:[^\s\\/:*?"<>|=;,()\[\]]+|[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,4})/)*(?:[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,3}\.[A-Za-z0-9]{1,8}|[^\s.\\/:*?"<>|=;,()\[\]]+ [A-Z][A-Za-z0-9._-]+|[^\s\\/:*?"<>|=;,()\[\]]+)?)?`)

	telemetryVersionRe   = regexp.MustCompile(`^[vV]?[0-9]+(?:\.[0-9]+){1,3}(?:-[A-Za-z0-9][A-Za-z0-9._-]*)?(?:\+[A-Za-z0-9][A-Za-z0-9._-]*)?$`)
	telemetryEventNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)
	telemetryErrorCodeRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	telemetryToolNameRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)
	telemetryModelIDRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(?:/[A-Za-z0-9][A-Za-z0-9._-]*){0,2}(?::[A-Za-z0-9][A-Za-z0-9._-]*)?$`)

	allowedTelemetryOS = map[string]string{
		"windows": "windows",
		"win32":   "windows",
		"darwin":  "darwin",
		"macos":   "darwin",
		"linux":   "linux",
		"android": "android",
		"ios":     "ios",
		"freebsd": "freebsd",
		"unknown": "unknown",
	}

	allowedTelemetryArch = map[string]string{
		"amd64":   "amd64",
		"x86_64":  "amd64",
		"x64":     "amd64",
		"arm64":   "arm64",
		"aarch64": "arm64",
		"386":     "386",
		"x86":     "386",
		"ia32":    "386",
		"arm":     "arm",
		"unknown": "unknown",
	}
)

// KikiTelemetryBatchDefaults carries optional batch-root client metadata that
// individual events inherit whenever their own field is absent or fails validation.
type KikiTelemetryBatchDefaults struct {
	KikiVersion string
	OS          string
	Arch        string
}

type KikiTelemetryEventInput struct {
	TS              string `json:"ts"`
	KikiVersion     string `json:"kiki_version"`
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	Category        string `json:"category"`
	Event           string `json:"event"`
	ErrorCode       string `json:"error_code"`
	ErrorType       string `json:"error_type"`
	StatusCode      int    `json:"status_code"`
	ModelID         string `json:"model_id"`
	ProviderID      string `json:"provider_id"`
	ToolName        string `json:"tool_name"`
	DurationMs      int64  `json:"duration_ms"`
	MessageRedacted string `json:"message_redacted"`
	Message         string `json:"message"`
}

type KikiTelemetryServiceParams struct {
	fx.In
	Ent *ent.Client
}

type KikiTelemetryService struct {
	*AbstractService
	writeMu sync.Mutex
	maxRows int
}

func NewKikiTelemetryService(p KikiTelemetryServiceParams) *KikiTelemetryService {
	return &KikiTelemetryService{
		AbstractService: &AbstractService{db: p.Ent},
		maxRows:         KikiTelemetryDefaultMaxRows,
	}
}

// SetRetentionForTest overrides the hard row cap in unit tests.
func (s *KikiTelemetryService) SetRetentionForTest(maxRows int, _ int64) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if maxRows > 0 {
		s.maxRows = maxRows
	}
}

var telemetryPosixRoots = []string{
	"Users", "home", "mnt", "opt", "var", "tmp", "etc", "root",
	"Volumes", "private", "proc", "srv", "run", "Library",
	"Applications", "System", "data", "workspace",
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isASCIIAlnum(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9')
}

func isASCIIWordByte(c byte) bool {
	return isASCIIAlnum(c) || c == '_'
}

func isAuthTokenByte(c byte) bool {
	return isASCIIAlnum(c) || c == '.' || c == '_' || c == '~' || c == '+' || c == '/' || c == '=' || c == '-'
}

func hasUnicodeASCIIFold(s string) bool {
	// U+017F (ſ -> s/S) and U+212A (K -> k/K) are the only non-ASCII runes in
	// Unicode whose simple case folding maps to ASCII letters under Go RE2 (?i).
	return strings.Contains(s, "\u017f") || strings.Contains(s, "\u212a")
}

func equalFoldASCII(s, lowerLit string) bool {
	if len(s) != len(lowerLit) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerLit[i] {
			return false
		}
	}
	return true
}

func containsFoldASCII(s, lowerLit string) bool {
	n := len(lowerLit)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	first := lowerLit[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	for i := 0; i <= len(s)-n; i++ {
		if (s[i] == first || s[i] == firstUpper) && equalFoldASCII(s[i:i+n], lowerLit) {
			return true
		}
	}
	return false
}

func hasWordBefore(s string, end int, lowerWord string) bool {
	n := len(lowerWord)
	if end < n {
		return false
	}
	start := end - n
	if !equalFoldASCII(s[start:end], lowerWord) {
		return false
	}
	return start == 0 || !isASCIIWordByte(s[start-1])
}

func hasHexRun(s string, minLen int) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			run++
			if run >= minLen {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

func hasKnownKeyPrefix(s string) bool {
	n := len(s)
	for i := 0; i+3 < n; i++ {
		switch s[i] {
		case 's':
			if s[i+1] == 'k' && (s[i+2] == '-' || s[i+2] == '_') {
				return true
			}
		case 'a':
			if s[i+1] == 'h' && (s[i+2] == '-' || s[i+2] == '_') {
				return true
			}
			if strings.HasPrefix(s[i:], "axinv_") {
				return true
			}
		case 't':
			if strings.HasPrefix(s[i:], "tvly-") || strings.HasPrefix(s[i:], "tvly_") {
				return true
			}
		case 'e':
			if strings.HasPrefix(s[i:], "exa-") || strings.HasPrefix(s[i:], "exa_") {
				return true
			}
		case 'A':
			if strings.HasPrefix(s[i:], "AKIA") || strings.HasPrefix(s[i:], "ASIA") ||
				strings.HasPrefix(s[i:], "ABIA") || strings.HasPrefix(s[i:], "ACCA") ||
				strings.HasPrefix(s[i:], "AIza") {
				return true
			}
		case 'g':
			if s[i+1] == 'h' && s[i+3] == '_' && (s[i+2] == 'p' || s[i+2] == 'o' || s[i+2] == 'u' || s[i+2] == 's' || s[i+2] == 'r') {
				return true
			}
			if strings.HasPrefix(s[i:], "github_pat_") {
				return true
			}
		case 'x':
			if i+4 < n && s[i+1] == 'o' && s[i+2] == 'x' && s[i+4] == '-' &&
				(s[i+3] == 'b' || s[i+3] == 'a' || s[i+3] == 'p' || s[i+3] == 'r' || s[i+3] == 's') {
				return true
			}
		}
	}
	return false
}

func hasGenericKeyCandidate(s string) bool {
	n := len(s)
	for i := 2; i+24 < n; i++ {
		if s[i] != '-' && s[i] != '_' {
			continue
		}
		if !isASCIIAlnum(s[i-1]) {
			continue
		}
		run := 0
		for j := i + 1; j < n && isASCIIAlnum(s[j]); j++ {
			run++
			if run >= 24 {
				return true
			}
		}
	}
	return false
}

func hasAuthHeaderCandidate(s string, unicodeFold bool) bool {
	if unicodeFold {
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] != ':' && s[i] != '=' {
			continue
		}
		end := i
		for end > 0 && s[end-1] == ' ' {
			end--
		}
		if end > 0 && (s[end-1] == '"' || s[end-1] == '\'') {
			end--
		}
		if hasWordBefore(s, end, "authorization") {
			return true
		}
	}
	return false
}

func hasAuthSchemeCandidate(s string, unicodeFold bool) bool {
	if unicodeFold {
		return true
	}
	n := len(s)
	for i := 5; i+6 < n; i++ {
		if s[i] != ' ' {
			continue
		}
		if !hasWordBefore(s, i, "bearer") && !hasWordBefore(s, i, "basic") && !hasWordBefore(s, i, "token") {
			continue
		}
		j := i + 1
		for j < n && s[j] == ' ' {
			j++
		}
		run := 0
		for j < n && isAuthTokenByte(s[j]) {
			run++
			if run >= 6 {
				return true
			}
			j++
		}
	}
	return false
}

func hasSecretAssignCandidate(s string, unicodeFold bool) bool {
	if unicodeFold {
		return true
	}
	for i := 0; i < len(s); i++ {
		if s[i] != ':' && s[i] != '=' {
			continue
		}
		end := i
		for end > 0 && s[end-1] == ' ' {
			end--
		}
		if end > 0 && (s[end-1] == '"' || s[end-1] == '\'') {
			end--
		}
		if (end >= 3 && equalFoldASCII(s[end-3:end], "key")) ||
			(end >= 5 && equalFoldASCII(s[end-5:end], "token")) ||
			(end >= 6 && (equalFoldASCII(s[end-6:end], "secret") || equalFoldASCII(s[end-6:end], "passwd"))) ||
			(end >= 8 && equalFoldASCII(s[end-8:end], "password")) {
			return true
		}
	}
	return false
}

func hasWinDrivePath(s string, sep byte) bool {
	n := len(s)
	for i := 1; i+1 < n; i++ {
		if s[i] != ':' || s[i+1] != sep {
			continue
		}
		if !isASCIILetter(s[i-1]) {
			continue
		}
		if i >= 2 && isASCIIWordByte(s[i-2]) {
			continue
		}
		return true
	}
	return false
}

func hasPosixRoot(s string) bool {
	n := len(s)
	for i := 0; i+1 < n; i++ {
		if s[i] != '/' {
			continue
		}
		if i > 0 {
			switch s[i-1] {
			case ' ', '(', '[', '=', ',', ':', '"', '\'':
			default:
				continue
			}
		}
		rest := s[i+1:]
		for _, root := range telemetryPosixRoots {
			if strings.HasPrefix(rest, root) {
				return true
			}
		}
	}
	return false
}

func scrubUNCPaths(msg string) string {
	if strings.IndexByte(msg, '"') >= 0 {
		msg = telemetryDQuotedUNCPathRe.ReplaceAllString(msg, `"<path>"`)
	}
	if strings.IndexByte(msg, '\'') >= 0 {
		msg = telemetrySQuotedUNCPathRe.ReplaceAllString(msg, `'<path>'`)
	}
	return telemetryUNCPathRe.ReplaceAllStringFunc(msg, func(m string) string {
		// Preserve sentence-ending delimiter (: , ;) when immediately after the path.
		trim := len(m)
		for trim > 2 {
			switch m[trim-1] {
			case ':', ',', ';':
				trim--
			default:
				return "<path>" + m[trim:]
			}
		}
		return "<path>"
	})
}

// ScrubTelemetryMessage strips PEM key blocks, auth headers/schemes, JWTs,
// credential assignments, provider keys, invite codes, 64-hex tokens, emails,
// sensitive URLs, and Windows/UNC/POSIX filesystem paths (including paths with
// spaces), truncating on valid UTF-8 rune boundaries to <= 240 runes AND <= 500
// UTF-8 bytes so Ent's MaxLen(512) byte validator never rejects a batch.
func ScrubTelemetryMessage(raw string) string {
	msg := strings.TrimSpace(raw)
	if msg == "" {
		return ""
	}
	if !utf8.ValidString(msg) {
		msg = strings.ToValidUTF8(msg, "\uFFFD")
	}
	if strings.Contains(msg, "-----BEGIN ") {
		msg = telemetryPEMKeyRe.ReplaceAllString(msg, "[REDACTED_KEY]")
	}
	msg = strings.ReplaceAll(msg, "\r\n", " ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.ReplaceAll(msg, "\r", " ")
	msg = strings.ReplaceAll(msg, "\t", " ")
	msg = strings.ReplaceAll(msg, "\f", " ")

	unicodeFold := hasUnicodeASCIIFold(msg)
	if strings.Contains(msg, "://") {
		if unicodeFold || containsFoldASCII(msg, "/api/sub/") {
			msg = telemetrySubURLRe.ReplaceAllString(msg, "[REDACTED_URL]")
		}
		if strings.IndexByte(msg, '?') >= 0 || strings.IndexByte(msg, '&') >= 0 {
			msg = telemetryTokenURLRe.ReplaceAllString(msg, "[REDACTED_URL]")
		}
		if strings.IndexByte(msg, '@') >= 0 {
			msg = telemetryCredURLRe.ReplaceAllString(msg, "[REDACTED_URL]")
		}
		if unicodeFold || containsFoldASCII(msg, "file://") {
			msg = telemetryFileURLRe.ReplaceAllString(msg, "<path>")
		}
	}
	if hasAuthHeaderCandidate(msg, unicodeFold) {
		msg = telemetryAuthHeaderRe.ReplaceAllString(msg, "Authorization: [REDACTED]")
	}
	if hasAuthSchemeCandidate(msg, unicodeFold) {
		msg = telemetryAuthSchemeRe.ReplaceAllString(msg, "${1} [REDACTED]")
	}
	if strings.Contains(msg, "eyJ") {
		msg = telemetryJWTRe.ReplaceAllString(msg, "[REDACTED_TOKEN]")
	}
	if hasSecretAssignCandidate(msg, unicodeFold) {
		msg = telemetrySecretAssignRe.ReplaceAllString(msg, "${1}${2}${3}[REDACTED]")
	}
	if hasKnownKeyPrefix(msg) {
		msg = telemetryKnownKeyRe.ReplaceAllString(msg, "[REDACTED_KEY]")
	}
	if hasGenericKeyCandidate(msg) {
		msg = telemetryGenericKeyRe.ReplaceAllString(msg, "[REDACTED_KEY]")
	}
	if hasHexRun(msg, 64) {
		msg = telemetryHex64Re.ReplaceAllString(msg, "[REDACTED_TOKEN]")
	}
	if strings.IndexByte(msg, '@') >= 0 {
		msg = telemetryEmailRe.ReplaceAllString(msg, "[REDACTED_EMAIL]")
	}
	if strings.Contains(msg, `\\`) {
		msg = scrubUNCPaths(msg)
	}
	hasWinBackslash := unicodeFold || hasWinDrivePath(msg, '\\')
	hasWinSlash := unicodeFold || hasWinDrivePath(msg, '/')
	if hasWinBackslash || hasWinSlash {
		if strings.IndexByte(msg, '"') >= 0 {
			msg = telemetryDQuotedWinPathRe.ReplaceAllString(msg, `"<path>"`)
		}
		if strings.IndexByte(msg, '\'') >= 0 {
			msg = telemetrySQuotedWinPathRe.ReplaceAllString(msg, `'<path>'`)
		}
		if hasWinBackslash {
			msg = telemetryWinBackslashPathRe.ReplaceAllString(msg, "<path>")
		}
		if hasWinSlash {
			msg = telemetryWinSlashPathRe.ReplaceAllString(msg, "<path>")
		}
	}
	if hasPosixRoot(msg) {
		if strings.IndexByte(msg, '"') >= 0 {
			msg = telemetryDQuotedPosixPathRe.ReplaceAllString(msg, `"<path>"`)
		}
		if strings.IndexByte(msg, '\'') >= 0 {
			msg = telemetrySQuotedPosixPathRe.ReplaceAllString(msg, `'<path>'`)
		}
		msg = telemetryPosixPathRe.ReplaceAllString(msg, "${1}<path>")
	}
	return truncateRunesAndBytes(msg, KikiTelemetryMaxMessageRunes, KikiTelemetryMaxMessageBytes)
}

func containsSensitiveTelemetryValue(val string) bool {
	if strings.HasPrefix(val, "/") ||
		strings.Contains(val, `\`) ||
		strings.Contains(val, "://") ||
		strings.Contains(val, ":/") ||
		strings.Contains(val, "..") {
		return true
	}
	if strings.Contains(val, "eyJ") && telemetryJWTRe.MatchString(val) {
		return true
	}
	if hasKnownKeyPrefix(val) && telemetryKnownKeyRe.MatchString(val) {
		return true
	}
	if hasGenericKeyCandidate(val) && telemetryGenericKeyRe.MatchString(val) {
		return true
	}
	if hasHexRun(val, 64) && telemetryHex64Re.MatchString(val) {
		return true
	}
	if strings.IndexByte(val, '@') >= 0 && telemetryEmailRe.MatchString(val) {
		return true
	}
	unicodeFold := hasUnicodeASCIIFold(val)
	if hasAuthHeaderCandidate(val, unicodeFold) && telemetryAuthHeaderRe.MatchString(val) {
		return true
	}
	if hasSecretAssignCandidate(val, unicodeFold) && telemetrySecretAssignRe.MatchString(val) {
		return true
	}
	return false
}

func sanitizeTelemetryStrict(raw string, pattern *regexp.Regexp, maxBytes int) string {
	val := strings.TrimSpace(raw)
	if val == "" || len(val) > maxBytes || !pattern.MatchString(val) || containsSensitiveTelemetryValue(val) {
		return ""
	}
	return val
}

func sanitizeTelemetryIdentifier(raw string, maxBytes int) string {
	return sanitizeTelemetryStrict(raw, telemetryModelIDRe, maxBytes)
}

func sanitizeTelemetryVersion(raw string) string {
	val := strings.TrimSpace(raw)
	if strings.EqualFold(val, "unknown") {
		return "unknown"
	}
	return sanitizeTelemetryStrict(val, telemetryVersionRe, 64)
}

func sanitizeTelemetryEventName(raw string) string {
	return sanitizeTelemetryStrict(raw, telemetryEventNameRe, 128)
}

func sanitizeTelemetryErrorCode(raw string) string {
	return sanitizeTelemetryStrict(raw, telemetryErrorCodeRe, 128)
}

func sanitizeTelemetryToolName(raw string) string {
	return sanitizeTelemetryStrict(raw, telemetryToolNameRe, 128)
}

func sanitizeTelemetryModelID(raw string) string {
	return sanitizeTelemetryStrict(raw, telemetryModelIDRe, 128)
}

func sanitizeTelemetryOS(raw string) string {
	return allowedTelemetryOS[strings.ToLower(strings.TrimSpace(raw))]
}

func sanitizeTelemetryArch(raw string) string {
	return allowedTelemetryArch[strings.ToLower(strings.TrimSpace(raw))]
}

func truncateRunesAndBytes(s string, maxRunes, maxBytes int) string {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if (maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes) && (maxBytes <= 0 || len(s) <= maxBytes) {
		return s
	}
	runes := 0
	for i, r := range s {
		if maxRunes > 0 && runes >= maxRunes {
			return strings.TrimSpace(s[:i])
		}
		if maxBytes > 0 && i+utf8.RuneLen(r) > maxBytes {
			return strings.TrimSpace(s[:i])
		}
		runes++
	}
	return s
}

func (s *KikiTelemetryService) IngestEvents(ctx context.Context, key *ent.APIKey, events []KikiTelemetryEventInput) (int, error) {
	return s.IngestBatch(ctx, key, KikiTelemetryBatchDefaults{}, events)
}

func (s *KikiTelemetryService) IngestBatch(ctx context.Context, key *ent.APIKey, defaults KikiTelemetryBatchDefaults, events []KikiTelemetryEventInput) (int, error) {
	if key == nil || key.ID <= 0 || key.ProjectID <= 0 {
		return 0, fmt.Errorf("%w: active API key required", ErrInvalidAPIKey)
	}
	if len(events) == 0 || len(events) > KikiTelemetryMaxEventsPerBatch {
		return 0, fmt.Errorf("%w: events count must be between 1 and %d", ErrInvalidTelemetryPayload, KikiTelemetryMaxEventsPerBatch)
	}

	batchVersion := sanitizeTelemetryVersion(defaults.KikiVersion)
	batchOS := sanitizeTelemetryOS(defaults.OS)
	batchArch := sanitizeTelemetryArch(defaults.Arch)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	bypassCtx := authz.WithSystemBypass(ctx, "kiki-telemetry-ingest")
	var written int
	err := s.RunInTransaction(bypassCtx, func(txCtx context.Context) error {
		client := s.entFromContext(txCtx)

		cohort := ""
		if key.UserID > 0 {
			if u, err := client.User.Query().Where(user.IDEQ(key.UserID)).Select(user.FieldCohort).Only(txCtx); err == nil && u != nil {
				cohort = truncateRunesAndBytes(u.Cohort, 64, 64)
			}
		}

		builders := make([]*ent.KikiTelemetryEventCreate, 0, len(events))
		for _, ev := range events {
			cat := strings.ToLower(strings.TrimSpace(ev.Category))
			if _, ok := allowedTelemetryCategories[cat]; !ok {
				return fmt.Errorf("%w: unsupported category %q", ErrInvalidTelemetryPayload, ev.Category)
			}
			statusCode := ev.StatusCode
			if statusCode < 0 || statusCode > 999 {
				statusCode = 0
			}
			durationMs := ev.DurationMs
			if durationMs < 0 {
				durationMs = 0
			}
			rawErrorCode := strings.TrimSpace(ev.ErrorCode)
			if rawErrorCode == "" {
				rawErrorCode = strings.TrimSpace(ev.ErrorType)
			}
			rawMessage := ev.MessageRedacted
			if strings.TrimSpace(rawMessage) == "" {
				rawMessage = ev.Message
			}
			kikiVersion := sanitizeTelemetryVersion(ev.KikiVersion)
			if kikiVersion == "" || (kikiVersion == "unknown" && batchVersion != "" && batchVersion != "unknown") {
				kikiVersion = batchVersion
			}
			osVal := sanitizeTelemetryOS(ev.OS)
			if osVal == "" || (osVal == "unknown" && batchOS != "" && batchOS != "unknown") {
				osVal = batchOS
			}
			archVal := sanitizeTelemetryArch(ev.Arch)
			if archVal == "" || (archVal == "unknown" && batchArch != "" && batchArch != "unknown") {
				archVal = batchArch
			}
			builders = append(builders, client.KikiTelemetryEvent.Create().
				SetProjectID(key.ProjectID).
				SetAPIKeyID(key.ID).
				SetCohort(cohort).
				SetKikiVersion(kikiVersion).
				SetOs(osVal).
				SetArch(archVal).
				SetCategory(cat).
				SetEvent(sanitizeTelemetryEventName(ev.Event)).
				SetErrorCode(sanitizeTelemetryErrorCode(rawErrorCode)).
				SetStatusCode(statusCode).
				SetModelID(sanitizeTelemetryModelID(ev.ModelID)).
				SetToolName(sanitizeTelemetryToolName(ev.ToolName)).
				SetDurationMs(durationMs).
				SetMessageRedacted(ScrubTelemetryMessage(rawMessage)))
		}

		if err := client.KikiTelemetryEvent.CreateBulk(builders...).Exec(txCtx); err != nil {
			return err
		}
		if err := s.pruneExcessLocked(txCtx); err != nil {
			return err
		}
		written = len(builders)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return written, nil
}

// PruneExcess removes the oldest telemetry rows beyond s.maxRows.
func (s *KikiTelemetryService) PruneExcess(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	bypassCtx := authz.WithSystemBypass(ctx, "kiki-telemetry-prune")
	return s.pruneExcessLocked(bypassCtx)
}

func (s *KikiTelemetryService) pruneExcessLocked(ctx context.Context) error {
	if s.maxRows <= 0 {
		return nil
	}
	client := s.entFromContext(ctx)
	// Offset(s.maxRows) finds the highest ID strictly beyond the newest s.maxRows
	// rows; deleting ID <= cutoffID is idempotent even under concurrent multi-node
	// writers against a shared primary DB.
	cutoffIDs, err := client.KikiTelemetryEvent.Query().
		Order(ent.Desc(kikitelemetryevent.FieldID)).
		Offset(s.maxRows).
		Limit(1).
		IDs(ctx)
	if err != nil || len(cutoffIDs) == 0 {
		return err
	}
	_, err = client.KikiTelemetryEvent.Delete().
		Where(kikitelemetryevent.IDLTE(cutoffIDs[0])).
		Exec(ctx)
	return err
}

// Summary returns read-only aggregated error telemetry for admin operators.
func (s *KikiTelemetryService) Summary(ctx context.Context, hours int, cohort *string) (*objects.KikiTelemetrySummary, error) {
	u, ok := contexts.GetUser(ctx)
	if !ok || u == nil || u.Status != user.StatusActivated || u.AccessMode == user.AccessModePortal {
		return nil, fmt.Errorf("permission denied")
	}
	if !u.IsOwner && !scopes.HasSystemScope(u, scopes.ScopeReadRequests) {
		return nil, fmt.Errorf("permission denied")
	}

	if hours <= 0 {
		hours = 24
	}
	if hours > 24*30 {
		hours = 24 * 30
	}

	since := time.Now().UTC().Add(-time.Duration(hours) * time.Hour)
	bypassCtx := authz.WithSystemBypass(ctx, "admin-kiki-telemetry-summary")
	q := s.entFromContext(bypassCtx).KikiTelemetryEvent.Query().
		Where(kikitelemetryevent.CreatedAtGTE(since))
	if cohort != nil && strings.TrimSpace(*cohort) != "" {
		q.Where(kikitelemetryevent.CohortEQ(strings.TrimSpace(*cohort)))
	}

	rows, err := q.Order(ent.Desc(kikitelemetryevent.FieldCreatedAt), ent.Desc(kikitelemetryevent.FieldID)).All(bypassCtx)
	if err != nil {
		return nil, err
	}

	byError := make(map[string]int)
	byModel := make(map[string]int)
	byVersion := make(map[string]int)
	byCohort := make(map[string]int)

	recentLimit := min(50, len(rows))
	recent := make([]*objects.KikiTelemetryEventItem, 0, recentLimit)
	for i, r := range rows {
		errCode := sanitizeTelemetryErrorCode(r.ErrorCode)
		if errCode != "" {
			byError[errCode]++
		} else {
			byError["(none)"]++
		}
		modelID := sanitizeTelemetryModelID(r.ModelID)
		if modelID != "" {
			byModel[modelID]++
		}
		kikiVersion := sanitizeTelemetryVersion(r.KikiVersion)
		if kikiVersion != "" {
			byVersion[kikiVersion]++
		}
		cKey := r.Cohort
		if cKey == "" {
			cKey = "(unassigned)"
		}
		byCohort[cKey]++

		if i < recentLimit {
			recent = append(recent, &objects.KikiTelemetryEventItem{
				ID:              r.ID,
				ProjectID:       r.ProjectID,
				APIKeyID:        r.APIKeyID,
				Cohort:          r.Cohort,
				KikiVersion:     kikiVersion,
				OS:              sanitizeTelemetryOS(r.Os),
				Arch:            sanitizeTelemetryArch(r.Arch),
				Category:        r.Category,
				Event:           sanitizeTelemetryEventName(r.Event),
				ErrorCode:       errCode,
				StatusCode:      r.StatusCode,
				ModelID:         modelID,
				ToolName:        sanitizeTelemetryToolName(r.ToolName),
				DurationMs:      r.DurationMs,
				MessageRedacted: ScrubTelemetryMessage(r.MessageRedacted),
				CreatedAt:       r.CreatedAt,
			})
		}
	}

	toBreakdown := func(m map[string]int) []*objects.KikiTelemetryBreakdownItem {
		out := make([]*objects.KikiTelemetryBreakdownItem, 0, len(m))
		for k, v := range m {
			out = append(out, &objects.KikiTelemetryBreakdownItem{Key: k, Count: v})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Count != out[j].Count {
				return out[i].Count > out[j].Count
			}
			return out[i].Key < out[j].Key
		})
		return out
	}

	return &objects.KikiTelemetrySummary{
		Hours:         hours,
		TotalCount:    len(rows),
		ByErrorCode:   toBreakdown(byError),
		ByModelID:     toBreakdown(byModel),
		ByKikiVersion: toBreakdown(byVersion),
		ByCohort:      toBreakdown(byCohort),
		RecentEvents:  recent,
	}, nil
}
