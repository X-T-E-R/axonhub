package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
)

const kikiTelemetryMaxBodyBytes = 64 * 1024 // 64 KiB

type KikiTelemetryHandlersParams struct {
	fx.In
	AuthService          *biz.AuthService
	KikiTelemetryService *biz.KikiTelemetryService
}

type KikiTelemetryHandlers struct {
	auth       *biz.AuthService
	telemetry  *biz.KikiTelemetryService
	keyLimiter *middleware.IPRateLimiter
}

func NewKikiTelemetryHandlers(p KikiTelemetryHandlersParams) *KikiTelemetryHandlers {
	return &KikiTelemetryHandlers{
		auth:       p.AuthService,
		telemetry:  p.KikiTelemetryService,
		keyLimiter: middleware.NewIPRateLimiter(0.5, 30), // 30 req/min per API key
	}
}

// SetKeyLimiterForTest allows unit tests to override the per-key rate limiter.
func (h *KikiTelemetryHandlers) SetKeyLimiterForTest(l *middleware.IPRateLimiter) {
	h.keyLimiter = l
}

// kikiTelemetryBatchRequest matches the wire envelope emitted by agent-core-v2's
// ErrorTelemetryAppender (schema_version: 1).
//
// Intentional non-persistence in kiki_telemetry_events:
//   - ClientID is intentionally never stored in the database to preserve user
//     and device privacy (telemetry is scoped to project/api_key/cohort only).
//   - SchemaVersion is checked only against supported wire versions (0/omitted
//     for legacy callers or 1) and is not persisted.
//   - Per-event client timestamps (ts) and provider_id are accepted for wire
//     compatibility and intentionally not persisted in kiki_telemetry_events
//     (server ingestion time created_at is authoritative).
type kikiTelemetryBatchRequest struct {
	SchemaVersion int                           `json:"schema_version"`
	ClientID      string                        `json:"client_id"`
	KikiVersion   string                        `json:"kiki_version"`
	OS            string                        `json:"os"`
	Arch          string                        `json:"arch"`
	Events        []biz.KikiTelemetryEventInput `json:"events"`
}

// Ingest handles POST /v1/kiki/telemetry.
// It strictly requires an active Authorization: Bearer <key> credential and
// never falls back to AllowNoAuth.
func (h *KikiTelemetryHandlers) Ingest(c *gin.Context) {
	c.Header("Cache-Control", "no-store")

	token, ok := extractStrictBearerToken(c.GetHeader("Authorization"))
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"code": "unauthorized", "message": "Authorization: Bearer API key required"}})
		return
	}

	apiKey, err := h.auth.AuthenticateAPIKey(c.Request.Context(), token)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"code": "unauthorized", "message": "Invalid or inactive API key"}})
		return
	}
	if apiKey.Type != apikey.TypePersonal || !apiKey.PortalManaged {
		c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"code": "forbidden", "message": "Telemetry requires a portal-managed personal API key"}})
		return
	}
	if !middleware.IsAllowedAPIKeyIP(c, apiKey.AllowedIps) {
		c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"code": "ip_not_allowed", "message": "IP address is not allowed for this API key"}})
		return
	}

	if h.keyLimiter != nil && !h.keyLimiter.Allow("key:"+strconv.Itoa(apiKey.ID)) {
		c.Header("Retry-After", strconv.Itoa(h.keyLimiter.RetryAfterSeconds()))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": gin.H{"code": "rate_limit_exceeded", "message": "Telemetry rate limit exceeded"}})
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, kikiTelemetryMaxBodyBytes)
	dec := json.NewDecoder(c.Request.Body)
	var req kikiTelemetryBatchRequest
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": gin.H{"code": "payload_too_large", "message": "Telemetry payload exceeds 64 KiB limit"}})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"code": "invalid_payload", "message": "Invalid telemetry JSON"}})
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"code": "invalid_payload", "message": "Unexpected trailing payload"}})
		return
	}

	if req.SchemaVersion != 0 && req.SchemaVersion != 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"code": "invalid_payload", "message": "Unsupported telemetry schema_version"}})
		return
	}

	defaults := biz.KikiTelemetryBatchDefaults{
		KikiVersion: req.KikiVersion,
		OS:          req.OS,
		Arch:        req.Arch,
	}
	accepted, err := h.telemetry.IngestBatch(c.Request.Context(), apiKey, defaults, req.Events)
	if err != nil {
		if errors.Is(err, biz.ErrInvalidTelemetryPayload) {
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"code": "invalid_payload", "message": err.Error()}})
			return
		}
		log.Error(c.Request.Context(), "failed to ingest kiki telemetry", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"code": "internal_error", "message": "Failed to store telemetry"}})
		return
	}

	c.JSON(http.StatusAccepted, gin.H{"accepted": accepted})
}

func extractStrictBearerToken(header string) (string, bool) {
	header = strings.TrimSpace(header)
	if len(header) < 8 || !strings.EqualFold(header[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(header[7:])
	if tok == "" {
		return "", false
	}
	return tok, true
}
