package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/looplj/axonhub/internal/objects"
)

const (
	defaultKikiReleasesAPIURL = "https://api.github.com/repos/X-T-E-R/kiki/releases?per_page=5"
	defaultKikiReleasesWebURL = "https://github.com/X-T-E-R/kiki/releases/latest"
	kikiReleaseCacheTTL       = 5 * time.Minute
)

// KikiReleaseSnapshot represents the latest non-draft GitHub Release of Kiki
// (preferring the newest published tag, including active 0.6.x beta builds).
type KikiReleaseSnapshot struct {
	Tag         string            `json:"tag"`
	Version     string            `json:"version"`
	Prerelease  bool              `json:"prerelease"`
	PublishedAt string            `json:"publishedAt"`
	ReleaseURL  string            `json:"releaseUrl"`
	Assets      map[string]string `json:"assets"`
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

var globalKikiReleaseCache = &kikiReleaseSyncCache{
	apiURL: defaultKikiReleasesAPIURL,
	httpClient: &http.Client{
		Timeout: 8 * time.Second,
	},
}

// PublicOrigin returns the effective public portal origin (e.g. https://kiki.zjuam.art).
func (s *PortalService) PublicOrigin() string {
	return s.portalLab.EffectivePublicOrigin()
}

// LatestKikiRelease returns the cached or freshly synced latest Kiki release from GitHub.
func (s *PortalService) LatestKikiRelease(ctx context.Context) (*KikiReleaseSnapshot, error) {
	return globalKikiReleaseCache.get(ctx)
}

// ResolveKikiDownloadRedirect returns the direct GitHub asset download URL for a
// canonical target (`windows-x64`, `macos-arm64`, `macos-x64`, `linux-deb`,
// `linux-appimage`, `linux-cli-x64`, `linux-cli-arm64`, `darwin-cli-arm64`,
// `darwin-cli-x64`, `android-apk`, plus `.sha256` sidecars). For `*-cli-*` and
// `*.sha256` targets it never falls back to the HTML Releases page, returning
// ("", false) when the exact binary or checksum asset is unavailable.
func (s *PortalService) ResolveKikiDownloadRedirect(ctx context.Context, target string) (string, bool) {
	key := strings.ToLower(strings.TrimSpace(target))
	allowedTargets := map[string]bool{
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
	if !allowedTargets[key] {
		return "", false
	}
	strictBinaryOrChecksum := strings.Contains(key, "-cli-") || strings.HasSuffix(key, ".sha256")
	snap, err := s.LatestKikiRelease(ctx)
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
// backed by `/api/kiki/download/*` so newly published GitHub Releases take
// effect automatically without manual admin edits.
func DefaultAutoSyncedDownloads() []*objects.PortalDownloadLink {
	return []*objects.PortalDownloadLink{
		{
			Platform: "windows",
			Label:    "Kiki 桌面版 (Windows x64)",
			URL:      "/api/kiki/download/windows-x64",
			Note:     "GitHub 最新版自动同步 · 免管理员安装",
		},
		{
			Platform: "windows",
			Label:    "Git for Windows",
			URL:      "https://gitforwindows.org/",
			Note:     "供 Bash 工具运行脚本",
		},
		{
			Platform: "macos",
			Label:    "Kiki 桌面版 (macOS Apple Silicon)",
			URL:      "/api/kiki/download/macos-arm64",
			Note:     "M1–M4 芯片 · macOS 13.5+",
		},
		{
			Platform: "macos",
			Label:    "Kiki 桌面版 (macOS Intel)",
			URL:      "/api/kiki/download/macos-x64",
			Note:     "Intel 芯片 · macOS 13.5+",
		},
		{
			Platform: "linux",
			Label:    "Kiki 桌面版 (Linux x64 .deb)",
			URL:      "/api/kiki/download/linux-deb",
			Note:     "Ubuntu / Debian 桌面端（纯终端见下方一键命令）",
		},
	}
}
