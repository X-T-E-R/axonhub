package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

type PortalAdminUsageHandlersParams struct {
	fx.In
	PortalService *biz.PortalService
}

type PortalAdminUsageHandlers struct {
	portal *biz.PortalService
}

func NewPortalAdminUsageHandlers(p PortalAdminUsageHandlersParams) *PortalAdminUsageHandlers {
	return &PortalAdminUsageHandlers{portal: p.PortalService}
}

// GetUsageStats handles GET /admin/portal/usage-stats for administrators.
func (h *PortalAdminUsageHandlers) GetUsageStats(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")

	resp, err := h.portal.AdminUsageStats(c.Request.Context(), c.Query("period"))
	if err != nil {
		switch {
		case errors.Is(err, biz.ErrPortalUsageForbidden):
			c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"message": "permission denied"}})
		case errors.Is(err, biz.ErrInvalidPortalUsagePeriod):
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"message": err.Error()}})
		default:
			log.Error(c.Request.Context(), "failed to compute admin portal usage stats", log.Cause(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "failed to load usage statistics"}})
		}
		return
	}

	c.JSON(http.StatusOK, resp)
}
