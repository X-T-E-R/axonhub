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
)

const portalFeedbackMaxBodyBytes = 32 * 1024

type PortalFeedbackHandlersParams struct {
	fx.In
	PortalService *biz.PortalService
}

type PortalFeedbackHandlers struct {
	portal *biz.PortalService
}

func NewPortalFeedbackHandlers(p PortalFeedbackHandlersParams) *PortalFeedbackHandlers {
	return &PortalFeedbackHandlers{portal: p.PortalService}
}

// Submit handles POST /portal/feedback for authenticated portal members.
func (h *PortalFeedbackHandlers) Submit(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, portalFeedbackMaxBodyBytes)

	var input biz.SubmitPortalFeedbackInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": "invalid feedback JSON body"}})
		return
	}

	item, err := h.portal.SubmitFeedback(c.Request.Context(), input)
	if err != nil {
		if errors.Is(err, biz.ErrInvalidPortalFeedback) {
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": err.Error()}})
			return
		}
		if strings.Contains(err.Error(), "authentication required") {
			c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"message": "authentication required"}})
			return
		}
		log.Error(c.Request.Context(), "failed to submit portal feedback", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "failed to save feedback"}})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"item": item})
}

// ListMine handles GET /portal/feedback for authenticated portal members.
func (h *PortalFeedbackHandlers) ListMine(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")

	items, err := h.portal.ListMyFeedback(c.Request.Context())
	if err != nil {
		if strings.Contains(err.Error(), "authentication required") {
			c.JSON(http.StatusUnauthorized, gin.H{"error": gin.H{"message": "authentication required"}})
			return
		}
		log.Error(c.Request.Context(), "failed to list own portal feedback", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "failed to load feedback"}})
		return
	}

	c.JSON(http.StatusOK, gin.H{"items": items})
}

// AdminList handles GET /admin/portal/feedback for administrators.
func (h *PortalFeedbackHandlers) AdminList(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")

	limit := 100
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			limit = parsed
		}
	}

	items, err := h.portal.AdminListFeedback(c.Request.Context(), c.Query("status"), limit)
	if err != nil {
		switch {
		case errors.Is(err, biz.ErrPortalFeedbackForbidden):
			c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"message": "permission denied"}})
		case errors.Is(err, biz.ErrInvalidPortalFeedback):
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": err.Error()}})
		default:
			log.Error(c.Request.Context(), "failed to list admin portal feedback", log.Cause(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "failed to load feedback"}})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{"items": items})
}

// AdminUpdate handles PATCH /admin/portal/feedback/:id for administrators.
func (h *PortalFeedbackHandlers) AdminUpdate(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, portalFeedbackMaxBodyBytes)

	var input biz.AdminUpdatePortalFeedbackInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": "invalid feedback update JSON body"}})
		return
	}

	item, err := h.portal.AdminUpdateFeedback(c.Request.Context(), c.Param("id"), input)
	if err != nil {
		switch {
		case errors.Is(err, biz.ErrPortalFeedbackForbidden):
			c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"message": "permission denied"}})
		case errors.Is(err, biz.ErrPortalFeedbackNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "feedback item not found"}})
		case errors.Is(err, biz.ErrInvalidPortalFeedback):
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": err.Error()}})
		default:
			log.Error(c.Request.Context(), "failed to update portal feedback", log.Cause(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "failed to update feedback"}})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{"item": item})
}
