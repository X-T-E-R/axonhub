package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/objects"
)

const (
	defaultKikiReleasesAPIURL = "https://api.github.com/repos/X-T-E-R/kiki/releases?per_page=5"
	defaultKikiReleasesWebURL = "https://github.com/X-T-E-R/kiki/releases/latest"
	kikiReleaseCacheTTL       = 5 * time.Minute
	kikiMirrorStreamTimeout   = 30 * time.Minute
	kikiMirrorMaxRedirects    = 5

	GitForWindowsMirrorURL   = "https://registry.npmmirror.com/binary.html?path=git-for-windows/"
	GitForWindowsOfficialURL = "https://gitforwindows.org/"
)

var (
	ErrKikiTargetNotFound         = errors.New("unknown installer target")
	ErrKikiMirrorAssetUnavailable = errors.New("release binary asset unavailable")
)

// KikiMirrorStream carries a local or upstream release asset stream and its verified headers.
type KikiMirrorStream struct {
	Body          io.ReadCloser
	ContentLength int64
	ContentType   string
	Filename      string
}

// KikiReleaseSnapshot describes the latest Kiki release and any ready local special-edition targets.
// Assets and ReleaseURL describe the public GitHub release, independent of local overrides.
type KikiReleaseSnapshot struct {
	Tag            string            `json:"tag"`
	Version        string            `json:"version"`
	Prerelease     bool              `json:"prerelease"`
	PublishedAt    string            `json:"publishedAt"`
	ReleaseURL     string            `json:"releaseUrl"`
	Assets         map[string]string `json:"assets"`
	SpecialEdition bool              `json:"specialEdition,omitempty"`
	EditionLabel   string            `json:"editionLabel,omitempty"`
	SpecialTargets map[string]string `json:"specialTargets,omitempty"`
}

type githubReleaseEntry struct {
	TagName     string               `json:"tag_name"`
	HTMLURL     string               `json:"html_url"`
	Draft       bool                 `json:"draft"`
	Prerelease  bool                 `json:"prerelease"`
	PublishedAt string               `json:"published_at"`
	Assets      []githubReleaseAsset `json:"assets"`
}

type githubReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type kikiReleaseSyncCache struct {
	mu          sync.Mutex
	apiURL      string
	httpClient  *http.Client
	etag        string
	fetchedAt   time.Time
	lastSuccess *KikiReleaseSnapshot
}

var (
	globalKikiReleaseCache = &kikiReleaseSyncCache{
		apiURL: defaultKikiReleasesAPIURL,
		httpClient: &http.Client{
			Timeout: 8 * time.Second,
		},
	}

	kikiMirrorTransportMu sync.RWMutex
	kikiMirrorTransport   http.RoundTripper = http.DefaultTransport
)

// SetKikiMirrorTransportForTest overrides the HTTP transport used by OpenKikiMirrorStream
// in unit tests without relaxing the production GitHub host allowlist.
func SetKikiMirrorTransportForTest(rt http.RoundTripper) func() {
	kikiMirrorTransportMu.Lock()
	prev := kikiMirrorTransport
	if rt == nil {
		kikiMirrorTransport = http.DefaultTransport
	} else {
		kikiMirrorTransport = rt
	}
	kikiMirrorTransportMu.Unlock()
	return func() {
		kikiMirrorTransportMu.Lock()
		kikiMirrorTransport = prev
		kikiMirrorTransportMu.Unlock()
	}
}

// ValidateGitHubMirrorURL strictly enforces https:// on github.com or *.githubusercontent.com
// (no userinfo, no custom port other than 443) to prevent SSRF or open-proxy abuse.
func ValidateGitHubMirrorURL(rawURL string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u == nil {
		return nil, false
	}
	if !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return nil, false
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "github.com" || (strings.HasSuffix(host, ".githubusercontent.com") && len(host) > len(".githubusercontent.com")) {
		return u, true
	}
	return nil, false
}

// IsGitHubReleaseBinaryAssetURL rejects HTML GitHub Releases pages (/releases/latest,
// /releases/tag/...) so the mirror endpoint only streams actual release binaries/checksums.
func IsGitHubReleaseBinaryAssetURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	cleanPath := strings.TrimSpace(u.Path)
	if cleanPath == "" || cleanPath == "/" {
		return false
	}
	if host == "github.com" {
		return strings.Contains(cleanPath, "/releases/download/")
	}
	return strings.HasSuffix(host, ".githubusercontent.com")
}

func sanitizeMirrorFilename(rawName, fallbackTarget string) string {
	base := path.Base(strings.TrimSpace(rawName))
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	cleaned := strings.Trim(b.String(), ".")
	if cleaned == "" || cleaned == "latest" || cleaned == "download" {
		cleaned = "kiki-" + strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' {
				return r
			}
			return '-'
		}, strings.ToLower(strings.TrimSpace(fallbackTarget)))
	}
	return cleaned
}

// OpenKikiMirrorStream streams the local override when ready, otherwise the latest
// GitHub Release asset with strict redirect validation and no HTML fallback.
func (s *PortalService) OpenKikiMirrorStream(ctx context.Context, target string) (*KikiMirrorStream, int, error) {
	return s.OpenKikiMirrorStreamForMethod(ctx, target, http.MethodGet)
}

// OpenKikiMirrorStreamForMethod resolves headers (for HEAD) or opens a full body stream (for GET)
// from the local special-releases directory first, falling back to the verified GitHub Release asset.
func (s *PortalService) OpenKikiMirrorStreamForMethod(ctx context.Context, target, method string) (*KikiMirrorStream, int, error) {
	isHead := strings.EqualFold(strings.TrimSpace(method), http.MethodHead)
	key := strings.ToLower(strings.TrimSpace(target))
	if !allowedKikiReleaseTargets[key] {
		return nil, http.StatusNotFound, ErrKikiTargetNotFound
	}
	if stream := openKikiSpecialStream(key); stream != nil {
		if isHead {
			_ = stream.Body.Close()
			stream.Body = io.NopCloser(strings.NewReader(""))
		}
		return stream, http.StatusOK, nil
	}
	targetURL, ok := s.ResolveKikiDownloadRedirect(ctx, key)
	if !ok {
		return nil, http.StatusNotFound, ErrKikiTargetNotFound
	}
	parsedURL, allowed := ValidateGitHubMirrorURL(targetURL)
	if !allowed || !IsGitHubReleaseBinaryAssetURL(parsedURL) {
		return nil, http.StatusBadGateway, ErrKikiMirrorAssetUnavailable
	}
	filename := sanitizeMirrorFilename(parsedURL.Path, target)

	kikiMirrorTransportMu.RLock()
	rt := kikiMirrorTransport
	kikiMirrorTransportMu.RUnlock()

	client := &http.Client{
		Transport: rt,
		Timeout:   kikiMirrorStreamTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= kikiMirrorMaxRedirects {
				return errors.New("too many redirects")
			}
			u, ok := ValidateGitHubMirrorURL(req.URL.String())
			if !ok || !IsGitHubReleaseBinaryAssetURL(u) {
				return errors.New("redirect target outside github release asset allowlist")
			}
			return nil
		},
	}

	doUpstream := func(reqMethod string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, reqMethod, parsedURL.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "axonhub-kiki-portal-mirror/1.0")
		req.Header.Set("Accept", "application/octet-stream, text/plain;q=0.9, */*;q=0.8")
		return client.Do(req)
	}

	upstreamMethod := http.MethodGet
	if isHead {
		upstreamMethod = http.MethodHead
	}
	resp, err := doUpstream(upstreamMethod)
	if err == nil && isHead && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusMethodNotAllowed) {
		_ = resp.Body.Close()
		resp, err = doUpstream(http.MethodGet)
	}
	if err != nil {
		return nil, http.StatusBadGateway, ErrKikiMirrorAssetUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, http.StatusBadGateway, ErrKikiMirrorAssetUnavailable
	}
	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		_ = resp.Body.Close()
		return nil, http.StatusBadGateway, ErrKikiMirrorAssetUnavailable
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	body := resp.Body
	if isHead {
		_ = resp.Body.Close()
		body = io.NopCloser(strings.NewReader(""))
	}

	return &KikiMirrorStream{
		Body:          body,
		ContentLength: resp.ContentLength,
		ContentType:   contentType,
		Filename:      filename,
	}, http.StatusOK, nil
}

// PublicOrigin returns the effective public portal origin (e.g. https://kiki.zjuam.art).
func (s *PortalService) PublicOrigin() string {
	return s.portalLab.EffectivePublicOrigin()
}

// LatestKikiRelease layers the live local edition over the public GitHub snapshot.
func (s *PortalService) LatestKikiRelease(ctx context.Context) (*KikiReleaseSnapshot, error) {
	special := currentKikiSpecialRelease()
	snap, err := globalKikiReleaseCache.get(ctx)
	if len(special.targets) == 0 {
		return snap, err
	}
	return special.merge(snap), nil
}

var allowedKikiReleaseTargets = map[string]bool{
	"windows-x64":             true,
	"windows-x64.sha256":      true,
	"macos-arm64":             true,
	"macos-arm64.sha256":      true,
	"macos-x64":               true,
	"macos-x64.sha256":        true,
	"linux-deb":               true,
	"linux-deb.sha256":        true,
	"linux-appimage":          true,
	"linux-appimage.sha256":   true,
	"linux-cli-x64":           true,
	"linux-cli-x64.sha256":    true,
	"linux-cli-arm64":         true,
	"linux-cli-arm64.sha256":  true,
	"darwin-cli-arm64":        true,
	"darwin-cli-arm64.sha256": true,
	"darwin-cli-x64":          true,
	"darwin-cli-x64.sha256":   true,
	"android-apk":             true,
	"android-apk.sha256":      true,
}

// ResolveKikiDownloadRedirect returns the public GitHub download URL. CLI binaries
// and checksums require an exact asset and never fall back to the Releases page.
func (s *PortalService) ResolveKikiDownloadRedirect(ctx context.Context, target string) (string, bool) {
	key := strings.ToLower(strings.TrimSpace(target))
	if !allowedKikiReleaseTargets[key] {
		return "", false
	}
	strictBinaryOrChecksum := strings.Contains(key, "-cli-") || strings.HasSuffix(key, ".sha256")
	snap, err := globalKikiReleaseCache.get(ctx)
	if err == nil && snap != nil {
		if direct, ok := snap.Assets[key]; ok && direct != "" {
			return direct, true
		}
		if !strictBinaryOrChecksum && snap.ReleaseURL != "" {
			return snap.ReleaseURL, true
		}
	}
	if strictBinaryOrChecksum {
		return "", false
	}
	return defaultKikiReleasesWebURL, true
}

// SetKikiReleaseSnapshotForTest overrides the release cache in unit tests and
// returns a restore function.
func SetKikiReleaseSnapshotForTest(snap *KikiReleaseSnapshot, apiURL string) func() {
	globalKikiReleaseCache.mu.Lock()
	prevSnap := globalKikiReleaseCache.lastSuccess
	prevFetched := globalKikiReleaseCache.fetchedAt
	prevAPIURL := globalKikiReleaseCache.apiURL
	prevETag := globalKikiReleaseCache.etag

	globalKikiReleaseCache.lastSuccess = snap
	if snap != nil {
		globalKikiReleaseCache.fetchedAt = time.Now()
	} else {
		globalKikiReleaseCache.fetchedAt = time.Time{}
	}
	if apiURL != "" {
		globalKikiReleaseCache.apiURL = apiURL
	}
	globalKikiReleaseCache.etag = ""
	globalKikiReleaseCache.mu.Unlock()

	return func() {
		globalKikiReleaseCache.mu.Lock()
		globalKikiReleaseCache.lastSuccess = prevSnap
		globalKikiReleaseCache.fetchedAt = prevFetched
		globalKikiReleaseCache.apiURL = prevAPIURL
		globalKikiReleaseCache.etag = prevETag
		globalKikiReleaseCache.mu.Unlock()
	}
}

func (c *kikiReleaseSyncCache) get(ctx context.Context) (*KikiReleaseSnapshot, error) {
	c.mu.Lock()
	if c.lastSuccess != nil && time.Since(c.fetchedAt) < kikiReleaseCacheTTL {
		snap := c.lastSuccess
		c.mu.Unlock()
		return snap, nil
	}
	etag := c.etag
	stale := c.lastSuccess
	apiURL := c.apiURL
	client := c.httpClient
	c.mu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		if stale != nil {
			return stale, nil
		}
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "axonhub-kiki-portal-release-sync/1.0")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := client.Do(req)
	if err != nil {
		if stale != nil {
			return stale, nil
		}
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && stale != nil {
		c.mu.Lock()
		c.fetchedAt = time.Now()
		c.mu.Unlock()
		return stale, nil
	}
	if resp.StatusCode != http.StatusOK {
		if stale != nil {
			return stale, nil
		}
		return nil, fmt.Errorf("github releases returned status %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		if stale != nil {
			return stale, nil
		}
		return nil, err
	}

	snap, err := parseLatestKikiRelease(raw)
	if err != nil {
		if stale != nil {
			return stale, nil
		}
		return nil, err
	}

	c.mu.Lock()
	if newETag := strings.TrimSpace(resp.Header.Get("ETag")); newETag != "" {
		c.etag = newETag
	}
	c.lastSuccess = snap
	c.fetchedAt = time.Now()
	c.mu.Unlock()
	return snap, nil
}

// ParseLatestKikiReleaseForTest exposes GitHub release asset mapping for unit tests.
func ParseLatestKikiReleaseForTest(raw []byte) (*KikiReleaseSnapshot, error) {
	return parseLatestKikiRelease(raw)
}

func parseLatestKikiRelease(raw []byte) (*KikiReleaseSnapshot, error) {
	var releases []githubReleaseEntry
	if err := json.Unmarshal(raw, &releases); err != nil {
		return nil, err
	}
	for _, rel := range releases {
		if rel.Draft || strings.TrimSpace(rel.TagName) == "" {
			continue
		}
		version := strings.TrimPrefix(strings.TrimPrefix(rel.TagName, "kiki-"), "v")
		assets := make(map[string]string)
		for _, a := range rel.Assets {
			name := a.Name
			u := strings.TrimSpace(a.BrowserDownloadURL)
			if name == "" || u == "" || strings.HasSuffix(name, ".sha256") || strings.HasSuffix(name, ".sig") {
				continue
			}
			switch {
			case strings.HasSuffix(name, "_x64-setup.exe"):
				assets["windows-x64"] = u
				if shaURL := findAssetURL(rel.Assets, name+".sha256"); shaURL != "" {
					assets["windows-x64.sha256"] = shaURL
				}
			case strings.HasSuffix(name, "_aarch64.dmg"):
				assets["macos-arm64"] = u
				if shaURL := findAssetURL(rel.Assets, name+".sha256"); shaURL != "" {
					assets["macos-arm64.sha256"] = shaURL
				}
			case strings.HasSuffix(name, "_x64.dmg"):
				assets["macos-x64"] = u
				if shaURL := findAssetURL(rel.Assets, name+".sha256"); shaURL != "" {
					assets["macos-x64.sha256"] = shaURL
				}
			case strings.HasSuffix(name, "_amd64.deb"):
				assets["linux-deb"] = u
				if shaURL := findAssetURL(rel.Assets, name+".sha256"); shaURL != "" {
					assets["linux-deb.sha256"] = shaURL
				}
			case strings.HasSuffix(name, "_amd64.AppImage"):
				assets["linux-appimage"] = u
				if shaURL := findAssetURL(rel.Assets, name+".sha256"); shaURL != "" {
					assets["linux-appimage.sha256"] = shaURL
				}
			case strings.HasSuffix(name, "_android-release.apk"):
				assets["android-apk"] = u
				if shaURL := findAssetURL(rel.Assets, name+".sha256"); shaURL != "" {
					assets["android-apk.sha256"] = shaURL
				}
			case name == "kiki-linux-x64":
				assets["linux-cli-x64"] = u
				if shaURL := findAssetURL(rel.Assets, "kiki-linux-x64.sha256"); shaURL != "" {
					assets["linux-cli-x64.sha256"] = shaURL
				}
			case name == "kiki-linux-arm64":
				assets["linux-cli-arm64"] = u
				if shaURL := findAssetURL(rel.Assets, "kiki-linux-arm64.sha256"); shaURL != "" {
					assets["linux-cli-arm64.sha256"] = shaURL
				}
			case name == "kiki-darwin-arm64":
				assets["darwin-cli-arm64"] = u
				if shaURL := findAssetURL(rel.Assets, "kiki-darwin-arm64.sha256"); shaURL != "" {
					assets["darwin-cli-arm64.sha256"] = shaURL
				}
			case name == "kiki-darwin-x64":
				assets["darwin-cli-x64"] = u
				if shaURL := findAssetURL(rel.Assets, "kiki-darwin-x64.sha256"); shaURL != "" {
					assets["darwin-cli-x64.sha256"] = shaURL
				}
			}
		}
		if len(assets) == 0 {
			continue
		}
		relURL := strings.TrimSpace(rel.HTMLURL)
		if relURL == "" {
			relURL = defaultKikiReleasesWebURL
		}
		return &KikiReleaseSnapshot{
			Tag:         rel.TagName,
			Version:     "v" + version,
			Prerelease:  rel.Prerelease,
			PublishedAt: rel.PublishedAt,
			ReleaseURL:  relURL,
			Assets:      assets,
		}, nil
	}
	return nil, fmt.Errorf("no valid kiki release with installer assets found")
}

func findAssetURL(assets []githubReleaseAsset, exactName string) string {
	for _, a := range assets {
		if a.Name == exactName {
			return strings.TrimSpace(a.BrowserDownloadURL)
		}
	}
	return ""
}

// DefaultAutoSyncedDownloads builds the out-of-the-box Kiki installer links
// backed by `/api/kiki/mirror/*` (campus/domestic GitHub-free streaming mirror)
// and the domestic Git for Windows mirror so newly published GitHub Releases
// work immediately even without direct github.com connectivity.
func DefaultAutoSyncedDownloads() []*objects.PortalDownloadLink {
	return []*objects.PortalDownloadLink{
		{
			Platform: "windows",
			Label:    "Kiki 桌面版 (Windows x64)",
			URL:      "/api/kiki/mirror/windows-x64",
			Note:     "本站镜像直连 · 免连 GitHub · 免管理员安装",
		},
		{
			Platform: "windows",
			Label:    "Git for Windows（国内镜像直连）",
			URL:      GitForWindowsMirrorURL,
			Note:     "供 Bash 工具运行脚本 · 免连 GitHub",
		},
		{
			Platform: "macos",
			Label:    "Kiki 桌面版 (macOS Apple Silicon)",
			URL:      "/api/kiki/mirror/macos-arm64",
			Note:     "本站镜像直连 · M1–M4 芯片 · macOS 13.5+",
		},
		{
			Platform: "macos",
			Label:    "Kiki 桌面版 (macOS Intel)",
			URL:      "/api/kiki/mirror/macos-x64",
			Note:     "本站镜像直连 · Intel 芯片 · macOS 13.5+",
		},
		{
			Platform: "linux",
			Label:    "Kiki 桌面版 (Linux x64 .deb)",
			URL:      "/api/kiki/mirror/linux-deb",
			Note:     "本站镜像直连 · Ubuntu / Debian 桌面端（纯终端见下方一键命令）",
		},
	}
}
