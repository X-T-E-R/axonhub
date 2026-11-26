package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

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

// LatestKikiRelease serves live local release metadata alongside cached GitHub metadata.
func (h *PortalSkillsHandlers) LatestKikiRelease(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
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
// Passing `?mirror=1` delegates to MirrorKikiInstaller so callers can stream through this host.
func (h *PortalSkillsHandlers) DownloadKikiInstaller(c *gin.Context) {
	if m := strings.ToLower(strings.TrimSpace(c.Query("mirror"))); m == "1" || m == "true" {
		h.MirrorKikiInstaller(c)
		return
	}
	c.Header("Cache-Control", "no-cache")
	targetURL, ok := h.portal.ResolveKikiDownloadRedirect(c.Request.Context(), c.Param("target"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "unknown installer target"}})
		return
	}
	c.Redirect(http.StatusFound, targetURL)
}

// MirrorKikiInstaller handles GET and HEAD /api/kiki/mirror/:target by streaming the verified
// local or GitHub release asset directly through this server using a fixed 32 KiB buffer.
func (h *PortalSkillsHandlers) MirrorKikiInstaller(c *gin.Context) {
	c.Header("X-Content-Type-Options", "nosniff")
	stream, status, err := h.portal.OpenKikiMirrorStreamForMethod(c.Request.Context(), c.Param("target"), c.Request.Method)
	if err != nil {
		if errors.Is(err, biz.ErrKikiTargetNotFound) || status == http.StatusNotFound {
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "unknown installer target"}})
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"message": err.Error()}})
		return
	}
	defer stream.Body.Close()

	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", stream.Filename))
	if stream.ContentLength >= 0 {
		c.Header("Content-Length", strconv.FormatInt(stream.ContentLength, 10))
	}
	c.Header("Content-Type", stream.ContentType)
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		c.Writer.WriteHeaderNow()
		return
	}
	c.Status(http.StatusOK)

	buf := make([]byte, 32*1024)
	if _, copyErr := io.CopyBuffer(c.Writer, stream.Body, buf); copyErr != nil {
		log.Warn(c.Request.Context(), "interrupted kiki mirror installer stream", log.Cause(copyErr))
	}
}

// ServeKikiUpdaterAsset handles GET and HEAD /api/kiki/updater/*filepath by serving
// read-only desktop auto-updater metadata/assets from <specialReleasesDir>/updater.
func (h *PortalSkillsHandlers) ServeKikiUpdaterAsset(c *gin.Context) {
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Content-Type-Options", "nosniff")

	stream, status, err := h.portal.OpenKikiUpdaterStream(c.Param("filepath"))
	if err != nil {
		c.JSON(status, gin.H{"error": gin.H{"message": "updater asset not found"}})
		return
	}
	defer stream.Body.Close()

	if stream.ContentLength >= 0 {
		c.Header("Content-Length", strconv.FormatInt(stream.ContentLength, 10))
	}
	c.Header("Content-Type", stream.ContentType)
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		c.Writer.WriteHeaderNow()
		return
	}
	c.Status(http.StatusOK)

	buf := make([]byte, 32*1024)
	if _, copyErr := io.CopyBuffer(c.Writer, stream.Body, buf); copyErr != nil {
		log.Warn(c.Request.Context(), "interrupted kiki updater asset stream", log.Cause(copyErr))
	}
}

// DownloadCodexTasteArchive handles GET /api/codex/gpt-with-taste.tgz for GitHub-free
// Codex behavioral prompt & hooks installation.
func (h *PortalSkillsHandlers) DownloadCodexTasteArchive(c *gin.Context) {
	c.Header("Cache-Control", "public, max-age=3600")
	c.Header("X-Content-Type-Options", "nosniff")

	res, err := h.portal.PublicCodexTasteArchive()
	if err != nil {
		if errors.Is(err, biz.ErrSkillNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"message": "gpt-with-taste archive not found"}})
			return
		}
		log.Error(c.Request.Context(), "failed to serve gpt-with-taste archive", log.Cause(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": gin.H{"message": "gpt-with-taste archive unavailable"}})
		return
	}

	c.Header("ETag", res.ETag)
	if ifNoneMatchMatches(c.GetHeader("If-None-Match"), res.ETag) {
		c.Status(http.StatusNotModified)
		return
	}

	c.Header("Content-Disposition", `attachment; filename="gpt-with-taste.tgz"`)
	c.Header("Content-Length", strconv.Itoa(len(res.Bytes)))
	c.Data(http.StatusOK, "application/gzip", res.Bytes)
}

// RedirectInstallScript handles GET /install.sh by serving a self-contained POSIX
// shell bootstrapper that downloads the latest platform-matched Kiki CLI binary
// and its .sha256 digest (resolved live from GitHub Releases via this portal),
// rejects HTML responses, enforces SHA-256 verification before chmod +x and
// atomic installation into ~/.local/bin/kiki, and optionally applies `--apply <sub_url>`.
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
TMP_BIN="$(mktemp "${INSTALL_DIR}/.kiki.tmp.XXXXXX")"
TMP_SHA="$(mktemp "${INSTALL_DIR}/.kiki.sha256.XXXXXX")"
trap 'rm -f "${TMP_BIN}" "${TMP_SHA}"' EXIT

echo "Downloading latest Kiki CLI (${TARGET}) from ` + origin + `..."
if ! curl -fL -sS "` + origin + `/api/kiki/mirror/${TARGET}" -o "${TMP_BIN}"; then
  echo "Mirror unavailable, falling back to GitHub release redirect..." >&2
  curl -fL -sS "` + origin + `/api/kiki/download/${TARGET}" -o "${TMP_BIN}"
fi
if ! curl -fL -sS "` + origin + `/api/kiki/mirror/${TARGET}.sha256" -o "${TMP_SHA}"; then
  curl -fL -sS "` + origin + `/api/kiki/download/${TARGET}.sha256" -o "${TMP_SHA}"
fi

HEAD_BYTES="$(head -c 4 "${TMP_BIN}" | tr -d '\0')"
case "${HEAD_BYTES}" in
  "<"*|"<!DO"|"<!do"|"<htm"|"<HTM")
    echo "Error: downloaded Kiki binary is HTML instead of an executable." >&2
    exit 1
    ;;
esac

EXPECTED_SHA="$(awk '{print $1; exit}' "${TMP_SHA}" | tr '[:upper:]' '[:lower:]')"
case "${EXPECTED_SHA}" in
  *[!0-9a-f]*|"")
    echo "Error: invalid SHA-256 checksum payload." >&2
    exit 1
    ;;
esac
if [ "${#EXPECTED_SHA}" -ne 64 ]; then
  echo "Error: unexpected SHA-256 checksum length." >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL_SHA="$(sha256sum "${TMP_BIN}" | awk '{print $1}' | tr '[:upper:]' '[:lower:]')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL_SHA="$(shasum -a 256 "${TMP_BIN}" | awk '{print $1}' | tr '[:upper:]' '[:lower:]')"
else
  echo "Error: neither sha256sum nor shasum is available; refusing unverified binary." >&2
  exit 1
fi

if [ "${ACTUAL_SHA}" != "${EXPECTED_SHA}" ]; then
  echo "Error: SHA-256 checksum mismatch (expected ${EXPECTED_SHA}, got ${ACTUAL_SHA})." >&2
  exit 1
fi

chmod +x "${TMP_BIN}"
mv -f "${TMP_BIN}" "${INSTALL_DIR}/kiki"
echo "Installed Kiki CLI to ${INSTALL_DIR}/kiki (SHA-256 verified)"

if [ -n "${SUB_URL}" ]; then
  echo "Applying lab subscription..."
  "${INSTALL_DIR}/kiki" space subscribe "${SUB_URL}" || "${INSTALL_DIR}/kiki" space apply --yes "${SUB_URL}"
fi
`
	c.Header("Cache-Control", "public, max-age=120")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "text/x-shellscript; charset=utf-8", []byte(script))
}
