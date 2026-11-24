package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

type PortalSkillsHandlersParams struct {
	fx.In
	PortalService *biz.PortalService
}

type PortalSkillsHandlers struct {
	portal *biz.PortalService
}

func NewPortalSkillsHandlers(p PortalSkillsHandlersParams) *PortalSkillsHandlers {
	return &PortalSkillsHandlers{portal: p.PortalService}
}

// Serve dispatches /api/skills/index.json vs /api/skills/<slug>.tgz under one
// Gin param route to avoid radix-tree static/wildcard conflicts.
func (h *PortalSkillsHandlers) Serve(c *gin.Context) {
	if c.Param("slug") == "index.json" {
		h.Index(c)
		return
	}
	h.Download(c)
}

// Index handles GET /api/skills/index.json.
func (h *PortalSkillsHandlers) Index(c *gin.Context) {
	c.Header("Cache-Control", "public, max-age=60")
	c.Header("X-Content-Type-Options", "nosniff")

	res, err := h.portal.PublicSkillIndex()
	if err != nil {
		log.Error(c.Request.Context(), "failed to load lab skills index", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "skills index unavailable"}})
		return
	}

	c.Header("ETag", res.ETag)
	if ifNoneMatchMatches(c.GetHeader("If-None-Match"), res.ETag) {
		c.Status(http.StatusNotModified)
		return
	}

	c.JSON(http.StatusOK, res)
}

// Download handles GET /api/skills/:slug (accepting <slug>.tgz or <slug>).
func (h *PortalSkillsHandlers) Download(c *gin.Context) {
	c.Header("Cache-Control", "public, max-age=300")
	c.Header("X-Content-Type-Options", "nosniff")

	res, err := h.portal.PublicSkillArchive(c.Param("slug"))
	if err != nil {
		if errors.Is(err, biz.ErrSkillNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "skill not found"}})
			return
		}
		log.Error(c.Request.Context(), "failed to serve lab skill archive", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "skill archive unavailable"}})
		return
	}

	c.Header("ETag", res.ETag)
	if ifNoneMatchMatches(c.GetHeader("If-None-Match"), res.ETag) {
		c.Status(http.StatusNotModified)
		return
	}

	c.Header("Content-Disposition", `attachment; filename="`+res.Slug+`.tgz"`)
	c.Header("Content-Length", strconv.Itoa(len(res.Bytes)))
	c.Data(http.StatusOK, "application/gzip", res.Bytes)
}
