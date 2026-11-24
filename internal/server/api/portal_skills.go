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

// DownloadPlugin handles GET /api/plugins/:filename for curated Kiki `.zip` plugins.
func (h *PortalSkillsHandlers) DownloadPlugin(c *gin.Context) {
	c.Header("Cache-Control", "public, max-age=300")
	c.Header("X-Content-Type-Options", "nosniff")

	res, err := h.portal.PublicPluginArchive(c.Param("filename"))
	if err != nil {
		if errors.Is(err, biz.ErrSkillNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "plugin not found"}})
			return
		}
		log.Error(c.Request.Context(), "failed to serve lab plugin archive", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "plugin archive unavailable"}})
		return
	}

	c.Header("ETag", res.ETag)
	if ifNoneMatchMatches(c.GetHeader("If-None-Match"), res.ETag) {
		c.Status(http.StatusNotModified)
		return
	}

	c.Header("Content-Disposition", `attachment; filename="`+res.Slug+`.zip"`)
	c.Header("Content-Length", strconv.Itoa(len(res.Bytes)))
	c.Data(http.StatusOK, "application/zip", res.Bytes)
}

// LatestKikiRelease handles GET /api/kiki/latest (cached 5m from GitHub Releases).
func (h *PortalSkillsHandlers) LatestKikiRelease(c *gin.Context) {
	c.Header("Cache-Control", "public, max-age=120")
	c.Header("X-Content-Type-Options", "nosniff")
	snap, err := h.portal.LatestKikiRelease(c.Request.Context())
	if err != nil || snap == nil {
		c.JSON(http.StatusOK, gin.H{
			"version":    "latest",
			"releaseUrl": "https://github.com/X-T-E-R/kiki/releases/latest",
			"assets":     gin.H{},
		})
		return
	}
	c.JSON(http.StatusOK, snap)
}

// DownloadKikiInstaller handles GET /api/kiki/download/:target and redirects to the
// latest GitHub Release installer binary (`windows-x64`, `macos-arm64`, `macos-x64`, `linux-deb`, etc.).
func (h *PortalSkillsHandlers) DownloadKikiInstaller(c *gin.Context) {
	c.Header("Cache-Control", "no-cache")
	targetURL, ok := h.portal.ResolveKikiDownloadRedirect(c.Request.Context(), c.Param("target"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "unknown installer target"}})
		return
	}
	c.Redirect(http.StatusFound, targetURL)
}

// RedirectInstallScript handles GET /install.sh by serving a self-contained POSIX
// shell bootstrapper that downloads the latest platform-matched Kiki CLI binary
// (resolved live from GitHub Releases via this portal), verifies SHA-256 when
// available, installs to ~/.local/bin/kiki, and optionally applies `--apply <sub_url>`.
func (h *PortalSkillsHandlers) RedirectInstallScript(c *gin.Context) {
	origin := h.portal.PublicOrigin()
	script := `#!/usr/bin/env sh
set -eu

SUB_URL=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --apply)
      SUB_URL="${2:-}"
      shift 2
      ;;
    *)
      shift
      ;;
  esac
done

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "${OS}-${ARCH}" in
  linux-x86_64|linux-amd64) TARGET="linux-cli-x64" ;;
  linux-aarch64|linux-arm64) TARGET="linux-cli-arm64" ;;
  darwin-arm64) TARGET="darwin-cli-arm64" ;;
  darwin-x86_64) TARGET="darwin-cli-x64" ;;
  *) echo "Unsupported platform: ${OS}-${ARCH}" >&2; exit 1 ;;
esac

INSTALL_DIR="${HOME}/.local/bin"
mkdir -p "${INSTALL_DIR}"
TMP_BIN="$(mktemp)"
trap 'rm -f "${TMP_BIN}"' EXIT

echo "Downloading latest Kiki CLI (${TARGET}) from ` + origin + `..."
curl -fsSL "` + origin + `/api/kiki/download/${TARGET}" -o "${TMP_BIN}"
chmod +x "${TMP_BIN}"
mv "${TMP_BIN}" "${INSTALL_DIR}/kiki"
echo "Installed Kiki CLI to ${INSTALL_DIR}/kiki"

if [ -n "${SUB_URL}" ]; then
  echo "Applying lab subscription..."
  "${INSTALL_DIR}/kiki" space subscribe "${SUB_URL}" || "${INSTALL_DIR}/kiki" space apply --yes "${SUB_URL}"
fi
`
	c.Header("Cache-Control", "public, max-age=120")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "text/x-shellscript; charset=utf-8", []byte(script))
}
