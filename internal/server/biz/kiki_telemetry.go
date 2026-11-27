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
	KikiTelemetryMaxEventsPerBatch = 50
	KikiTelemetryMaxMessageRunes   = 240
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

	telemetryKeyRe             = regexp.MustCompile(`\b(?:sk|ah|tvly|exa)[-_][A-Za-z0-9._-]{6,}\b|\baxinv_[A-Za-z0-9_-]{8,}\b|\b[A-Za-z][A-Za-z0-9]{1,11}[-_][A-Za-z0-9]{24,}\b`)
	telemetryHex64Re           = regexp.MustCompile(`\b[0-9a-fA-F]{64}\b`)
	telemetryBearerRe          = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{6,}`)
	telemetryEmailRe           = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	telemetrySubURLRe          = regexp.MustCompile(`(?i)https?://[^\s"'<>]*/api/sub/[^\s"'<>]+`)
	telemetryTokenURLRe        = regexp.MustCompile(`(?i)https?://[^\s"'<>]*[?&](?:token|key|api_key|apikey|secret|auth|sig|signature|password)=[^\s"'<>]+`)
	telemetryDQuotedWinPathRe   = regexp.MustCompile(`(?i)"[A-Z]:[\\/][^"\r\n]+"`)
	telemetrySQuotedWinPathRe   = regexp.MustCompile(`(?i)'[A-Z]:[\\/][^'\r\n]+'`)
	telemetryDQuotedPosixPathRe = regexp.MustCompile(`"/(?:Users|home|mnt|opt|var|tmp|etc|root|Volumes|private|proc|srv|run|Library|Applications|System|data|workspace)(?:/[^"\r\n]*)?"`)
	telemetrySQuotedPosixPathRe = regexp.MustCompile(`'/(?:Users|home|mnt|opt|var|tmp|etc|root|Volumes|private|proc|srv|run|Library|Applications|System|data|workspace)(?:/[^'\r\n]*)?'`)
	// Unquoted Windows paths (both backslash and forward-slash forms), including
	// multi-word directory/user segments (e.g. `C:\Users\Alex Smith\Documents\notes.txt`,
	// `D:/My Files/secret.pdf`) and bare home dirs (`C:\Users\Alex Smith`) without
	// leaving trailing personal names.
	telemetryWinBackslashPathRe = regexp.MustCompile(`(?i)\b[A-Z]:\\(?:(?:[^\s\\/:*?"<>|=;,()\[\]]+|[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,4})\\)*(?:[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,3}\.[A-Za-z0-9]{1,8}|[^\s.\\/:*?"<>|=;,()\[\]]+ (?-i:[A-Z])[A-Za-z0-9._-]+|[^\s\\/:*?"<>|=;,()\[\]]+)?`)
	telemetryWinSlashPathRe     = regexp.MustCompile(`(?i)\b[A-Z]:/(?:(?:[^\s\\/:*?"<>|=;,()\[\]]+|[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,4})/)*(?:[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,3}\.[A-Za-z0-9]{1,8}|[^\s.\\/:*?"<>|=;,()\[\]]+ (?-i:[A-Z])[A-Za-z0-9._-]+|[^\s\\/:*?"<>|=;,()\[\]]+)?`)
	// Unquoted POSIX filesystem paths starting at token boundary (so HTTP URLs are unaffected),
	// covering /Users, /home, /mnt, /opt, /var, /tmp, /etc, /root, etc., including
	// space-containing user/folder segments.
	telemetryPosixPathRe = regexp.MustCompile(`(^|[\s(\[=,:])/(?:Users|home|mnt|opt|var|tmp|etc|root|Volumes|private|proc|srv|run|Library|Applications|System|data|workspace)(?:/(?:(?:[^\s\\/:*?"<>|=;,()\[\]]+|[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,4})/)*(?:[^\s.\\/:*?"<>|=;,()\[\]]+(?: [^\s.\\/:*?"<>|=;,()\[\]]+){1,3}\.[A-Za-z0-9]{1,8}|[^\s.\\/:*?"<>|=;,()\[\]]+ [A-Z][A-Za-z0-9._-]+|[^\s\\/:*?"<>|=;,()\[\]]+)?)?`)
	telemetryIdentRe     = regexp.MustCompile(`^[A-Za-z0-9._:/+-]+$`)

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

// ScrubTelemetryMessage strips keys, invite codes, bearer headers, emails,
// tokenized URLs, 64-hex tokens, and Windows/POSIX filesystem paths (including
// paths with spaces), truncating to <= 240 runes.
func ScrubTelemetryMessage(raw string) string {
	msg := strings.TrimSpace(raw)
	if msg == "" {
		return ""
	}
	msg = strings.ReplaceAll(msg, "\r\n", " ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.ReplaceAll(msg, "\r", " ")
	msg = telemetrySubURLRe.ReplaceAllString(msg, "[REDACTED_URL]")
	msg = telemetryTokenURLRe.ReplaceAllString(msg, "[REDACTED_URL]")
	msg = telemetryBearerRe.ReplaceAllString(msg, "Bearer [REDACTED]")
	msg = telemetryKeyRe.ReplaceAllString(msg, "[REDACTED_KEY]")
	msg = telemetryHex64Re.ReplaceAllString(msg, "[REDACTED_TOKEN]")
	msg = telemetryEmailRe.ReplaceAllString(msg, "[REDACTED_EMAIL]")
	msg = telemetryDQuotedWinPathRe.ReplaceAllString(msg, `"<path>"`)
	msg = telemetrySQuotedWinPathRe.ReplaceAllString(msg, `'<path>'`)
	msg = telemetryDQuotedPosixPathRe.ReplaceAllString(msg, `"<path>"`)
	msg = telemetrySQuotedPosixPathRe.ReplaceAllString(msg, `'<path>'`)
	msg = telemetryWinBackslashPathRe.ReplaceAllString(msg, "<path>")
	msg = telemetryWinSlashPathRe.ReplaceAllString(msg, "<path>")
	msg = telemetryPosixPathRe.ReplaceAllString(msg, "${1}<path>")
	return truncateRunes(msg, KikiTelemetryMaxMessageRunes)
}

func sanitizeTelemetryIdentifier(raw string, maxRunes int) string {
	val := strings.TrimSpace(raw)
	if val == "" {
		return ""
	}
	// Reject URLs, filesystem paths (POSIX absolute or Windows drive/home paths),
	// traversal segments, emails, API keys, and 64-hex tokens.
	if strings.HasPrefix(val, "/") ||
		strings.Contains(val, `\`) ||
		strings.Contains(val, "://") ||
		strings.Contains(val, ":/") ||
		strings.Contains(val, "..") ||
		telemetryWinBackslashPathRe.MatchString(val) ||
		telemetryWinSlashPathRe.MatchString(val) ||
		telemetryPosixPathRe.MatchString(val) ||
		telemetryKeyRe.MatchString(val) ||
		telemetryHex64Re.MatchString(val) ||
		telemetryEmailRe.MatchString(val) {
		return ""
	}
	if !telemetryIdentRe.MatchString(val) {
		return ""
	}
	return truncateRunes(val, maxRunes)
}

func sanitizeTelemetryOS(raw string) string {
	return allowedTelemetryOS[strings.ToLower(strings.TrimSpace(raw))]
}

func sanitizeTelemetryArch(raw string) string {
	return allowedTelemetryArch[strings.ToLower(strings.TrimSpace(raw))]
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func (s *KikiTelemetryService) IngestEvents(ctx context.Context, key *ent.APIKey, events []KikiTelemetryEventInput) (int, error) {
	if key == nil || key.ID <= 0 || key.ProjectID <= 0 {
		return 0, fmt.Errorf("%w: active API key required", ErrInvalidAPIKey)
	}
	if len(events) == 0 || len(events) > KikiTelemetryMaxEventsPerBatch {
		return 0, fmt.Errorf("%w: events count must be between 1 and %d", ErrInvalidTelemetryPayload, KikiTelemetryMaxEventsPerBatch)
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	bypassCtx := authz.WithSystemBypass(ctx, "kiki-telemetry-ingest")
	var written int
	err := s.RunInTransaction(bypassCtx, func(txCtx context.Context) error {
		client := s.entFromContext(txCtx)

		cohort := ""
		if key.UserID > 0 {
			if u, err := client.User.Query().Where(user.IDEQ(key.UserID)).Select(user.FieldCohort).Only(txCtx); err == nil && u != nil {
				cohort = truncateRunes(u.Cohort, 64)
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
			builders = append(builders, client.KikiTelemetryEvent.Create().
				SetProjectID(key.ProjectID).
				SetAPIKeyID(key.ID).
				SetCohort(cohort).
				SetKikiVersion(sanitizeTelemetryIdentifier(ev.KikiVersion, 64)).
				SetOs(sanitizeTelemetryOS(ev.OS)).
				SetArch(sanitizeTelemetryArch(ev.Arch)).
				SetCategory(cat).
				SetEvent(sanitizeTelemetryIdentifier(ev.Event, 128)).
				SetErrorCode(sanitizeTelemetryIdentifier(rawErrorCode, 128)).
				SetStatusCode(statusCode).
				SetModelID(sanitizeTelemetryIdentifier(ev.ModelID, 128)).
				SetToolName(sanitizeTelemetryIdentifier(ev.ToolName, 128)).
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
		if r.ErrorCode != "" {
			byError[r.ErrorCode]++
		} else {
			byError["(none)"]++
		}
		if r.ModelID != "" {
			byModel[r.ModelID]++
		}
		if r.KikiVersion != "" {
			byVersion[r.KikiVersion]++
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
				KikiVersion:     r.KikiVersion,
				OS:              r.Os,
				Arch:            r.Arch,
				Category:        r.Category,
				Event:           r.Event,
				ErrorCode:       r.ErrorCode,
				StatusCode:      r.StatusCode,
				ModelID:         r.ModelID,
				ToolName:        r.ToolName,
				DurationMs:      r.DurationMs,
				MessageRedacted: r.MessageRedacted,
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
