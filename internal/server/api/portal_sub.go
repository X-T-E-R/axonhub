package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
)

type PortalSubHandlersParams struct {
	fx.In
	PortalService *biz.PortalService
}

type PortalSubHandlers struct {
	portal         *biz.PortalService
	invalidLimiter *middleware.IPRateLimiter
}

func NewPortalSubHandlers(p PortalSubHandlersParams) *PortalSubHandlers {
	return &PortalSubHandlers{
		portal:         p.PortalService,
		invalidLimiter: middleware.NewIPRateLimiter(0.25, 15), // 15 burst, 15/min refill on invalid lookups
	}
}

// SetInvalidLimiterForTest allows unit tests to inject a tight rate limiter.
func (h *PortalSubHandlers) SetInvalidLimiterForTest(l *middleware.IPRateLimiter) {
	h.invalidLimiter = l
}

// Download handles GET /api/sub/:tokenWithExt.
// Auth is always evaluated BEFORE If-None-Match so revoked/disabled/invalid
// tokens can never receive a 304 Not Modified response.
func (h *PortalSubHandlers) Download(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")

	clientIP := middleware.ClientRateLimitIP(c)
	// Atomically reserve a lookup token before token validation / DB lookup so
	// concurrent brute-force requests cannot slip past the budget; valid
	// resolutions immediately refund the token below.
	if h.invalidLimiter != nil && !h.invalidLimiter.Allow(clientIP) {
		c.Header("Retry-After", strconv.Itoa(h.invalidLimiter.RetryAfterSeconds()))
		c.JSON(http.StatusTooManyRequests, gin.H{"error": gin.H{"message": "too many invalid requests"}})
		return
	}

	rawParam := strings.TrimSpace(c.Param("tokenWithExt"))
	token := strings.TrimSuffix(rawParam, ".tgz")
	if !biz.IsValidHex64(token) {
		c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "not found"}})
		return
	}

	resolved, err := h.portal.ResolveSubscriptionByToken(c.Request.Context(), token)
	if err != nil {
		if errors.Is(err, biz.ErrSubscriptionNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "not found"}})
			return
		}
		if h.invalidLimiter != nil {
			h.invalidLimiter.Refund(clientIP)
		}
		log.Error(c.Request.Context(), "failed to resolve portal subscription", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "subscription unavailable"}})
		return
	}
	if h.invalidLimiter != nil {
		h.invalidLimiter.Refund(clientIP)
	}

	c.Header("Vary", "X-Kiki-Version, User-Agent")
	clientVersion := biz.ExtractKikiClientVersion(c.GetHeader("X-Kiki-Version"), c.GetHeader("User-Agent"))
	rendered, err := h.portal.RenderSubscriptionPackForClient(resolved, clientVersion)
	if err != nil {
		log.Error(c.Request.Context(), "failed to render portal subscription pack", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "subscription unavailable"}})
		return
	}

	c.Header("ETag", rendered.ETag)
	if ifNoneMatchMatches(c.GetHeader("If-None-Match"), rendered.ETag) {
		c.Status(http.StatusNotModified)
		return
	}

	c.Header("Content-Disposition", `attachment; filename="kiki-lab-space.tgz"`)
	c.Header("Content-Length", strconv.Itoa(len(rendered.Bytes)))
	c.Data(http.StatusOK, "application/gzip", rendered.Bytes)
}

// ifNoneMatchMatches implements RFC 9110 weak entity-tag comparison for
// If-None-Match headers (supporting "*", comma-separated lists, and W/ tags).
func ifNoneMatchMatches(headerVal, etag string) bool {
	headerVal = strings.TrimSpace(headerVal)
	if headerVal == "" || etag == "" {
		return false
	}
	if headerVal == "*" {
		return true
	}
	canonicalTarget := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for _, part := range strings.Split(headerVal, ",") {
		cand := strings.TrimSpace(part)
		if cand == "" {
			continue
		}
		if cand == "*" {
			return true
		}
		cand = strings.TrimPrefix(cand, "W/")
		if cand == canonicalTarget {
			return true
		}
	}
	return false
}
