package biz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/looplj/axonhub/internal/objects"
)

const maxSkillIndexBytes = 1 << 20 // 1 MiB

var (
	ErrSkillNotFound = errors.New("skill not found")

	canonicalSkillSlugRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	canonicalPluginZipRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}\.zip$`)

	defaultSkillsSearchDirs = []string{
		"E:/kiki-wt/.tmp/lab-kiki-pack/skills",
		"/opt/axonhub/lab-kiki-pack/skills",
	}
	defaultPluginsSearchDirs = []string{
		"E:/kiki-wt/.tmp/lab-kiki-pack/plugins",
		"/opt/axonhub/lab-kiki-pack/plugins",
	}
	defaultCodexSearchDirs = []string{
		"E:/kiki-wt/.tmp/lab-kiki-pack/codex",
		"/opt/axonhub/lab-kiki-pack/codex",
	}
)

type skillIndexFile struct {
	Skills []skillIndexRawEntry `json:"skills"`
}

type skillIndexRawEntry struct {
	Slug                  string   `json:"slug"`
	Name                  string   `json:"name"`
	Title                 string   `json:"title"`
	Category              string   `json:"category"`
	CategoryLabel         string   `json:"category_label"`
	Summary               string   `json:"summary"`
	Description           string   `json:"description"`
	WhenToUse             string   `json:"when_to_use"`
	Tags                  []string `json:"tags"`
	RequiresAxonResources []string `json:"requires_axon_resources"`
	Featured              bool     `json:"featured"`
	Version               string   `json:"version"`
	SHA256                string   `json:"sha256"`
	SizeBytes             int64    `json:"sizeBytes"`
	SizeBytesSnake        int64    `json:"size_bytes"`
	Size                  int64    `json:"size"`
	AIInstallPrompt       string   `json:"aiInstallPrompt"`
	InstallPrompt         string   `json:"install_prompt"`
}

type cachedSkillArchive struct {
	exists    bool
	mtimeNano int64
	size      int64
	sha256    string
}

type skillShelfSnapshot struct {
	dir       string
	mtimeNano int64
	size      int64
	items     []*objects.PortalSkillItem
	bySlug    map[string]*objects.PortalSkillItem
	etag      string
}

type skillShelfCache struct {
	mu       sync.RWMutex
	snapshot *skillShelfSnapshot
	archives map[string]cachedSkillArchive
}

func newSkillShelfCache() *skillShelfCache {
	return &skillShelfCache{
		archives: make(map[string]cachedSkillArchive),
	}
}

func (c PortalLabConfig) resolveSkillsDir() string {
	for _, candidate := range []string{
		strings.TrimSpace(c.SkillsDir),
		strings.TrimSpace(os.Getenv("AXONHUB_LAB_SKILLS_DIR")),
	} {
		if candidate != "" {
			return candidate
		}
	}
	for _, candidate := range defaultSkillsSearchDirs {
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
	}
	return ""
}

// SkillIndexResult carries the hot-reloaded public skill catalog and strong ETag.
type SkillIndexResult struct {
	Skills []*objects.PortalSkillItem `json:"skills"`
	ETag   string                     `json:"-"`
}

// SkillArchiveResult holds one allowlisted skill tarball and its integrity metadata.
type SkillArchiveResult struct {
	Slug      string
	Bytes     []byte
	SHA256    string
	SizeBytes int64
	ETag      string
}

// Skills returns the sanitized on-demand skill shelf for authenticated portal users.
func (s *PortalService) Skills(ctx context.Context) ([]*objects.PortalSkillItem, error) {
	if _, err := portalCurrentUser(ctx); err != nil {
		return nil, err
	}
	res, err := s.PublicSkillIndex()
	if err != nil {
		return nil, err
	}
	return res.Skills, nil
}

// PublicSkillIndex returns the allowlisted skill shelf index (empty list when
// the skills directory is not yet populated) with hot-reload by file mtime.
func (s *PortalService) PublicSkillIndex() (*SkillIndexResult, error) {
	snap, err := s.loadSkillShelfSnapshot()
	if err != nil {
		return nil, err
	}
	if snap == nil {
		return &SkillIndexResult{
			Skills: []*objects.PortalSkillItem{},
			ETag:   `"sha256-empty-skills"`,
		}, nil
	}
	return &SkillIndexResult{
		Skills: snap.items,
		ETag:   snap.etag,
	}, nil
}

// PublicSkillArchive validates slug strictly against the canonical pattern and
// index.json allowlist, enforces symlink confinement and bounded regular-file
// reading, and returns the tarball bytes.
func (s *PortalService) PublicSkillArchive(rawSlug string) (*SkillArchiveResult, error) {
	slug := strings.TrimSuffix(strings.TrimSpace(rawSlug), ".tgz")
	if !canonicalSkillSlugRe.MatchString(slug) {
		return nil, ErrSkillNotFound
	}
	snap, err := s.loadSkillShelfSnapshot()
	if err != nil || snap == nil {
		return nil, ErrSkillNotFound
	}
	item, ok := snap.bySlug[slug]
	if !ok || item == nil {
		return nil, ErrSkillNotFound
	}

	raw, _, err := readConfinedRegularFile(snap.dir, slug+".tgz", maxBasePackCompressedBytes)
	if err != nil {
		return nil, ErrSkillNotFound
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	if item.SHA256 != "" && !strings.EqualFold(item.SHA256, digest) {
		return nil, fmt.Errorf("skill %q integrity mismatch", slug)
	}
	return &SkillArchiveResult{
		Slug:      slug,
		Bytes:     raw,
		SHA256:    digest,
		SizeBytes: int64(len(raw)),
		ETag:      `"sha256-` + digest[:32] + `"`,
	}, nil
}

func (c PortalLabConfig) resolvePluginsDir() string {
	if sd := c.resolveSkillsDir(); sd != "" {
		sibling := filepath.Join(filepath.Dir(sd), "plugins")
		if st, err := os.Stat(sibling); err == nil && st.IsDir() {
			return sibling
		}
	}
	for _, candidate := range defaultPluginsSearchDirs {
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
	}
	return ""
}

// PublicPluginArchive serves an allowlisted `.zip` Kiki plugin bundle from the
// confined `plugins/` sibling directory with os.OpenRoot traversal protection.
func (s *PortalService) PublicPluginArchive(rawFilename string) (*SkillArchiveResult, error) {
	filename := strings.TrimSpace(rawFilename)
	if !canonicalPluginZipRe.MatchString(filename) || strings.Contains(filename, "..") {
		return nil, ErrSkillNotFound
	}
	dir := s.portalLab.resolvePluginsDir()
	if dir == "" {
		return nil, ErrSkillNotFound
	}
	raw, _, err := readConfinedRegularFile(dir, filename, maxBasePackCompressedBytes)
	if err != nil {
		return nil, ErrSkillNotFound
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	return &SkillArchiveResult{
		Slug:      strings.TrimSuffix(filename, ".zip"),
		Bytes:     raw,
		SHA256:    digest,
		SizeBytes: int64(len(raw)),
		ETag:      `"sha256-` + digest[:32] + `"`,
	}, nil
}

func (c PortalLabConfig) resolveCodexDir() string {
	if sd := c.resolveSkillsDir(); sd != "" {
		sibling := filepath.Join(filepath.Dir(sd), "codex")
		if st, err := os.Stat(sibling); err == nil && st.IsDir() {
			return sibling
		}
	}
	if bp := c.resolveBasePackPath(); bp != "" {
		sibling := filepath.Join(filepath.Dir(bp), "codex")
		if st, err := os.Stat(sibling); err == nil && st.IsDir() {
			return sibling
		}
	}
	for _, candidate := range defaultCodexSearchDirs {
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
	}
	return ""
}

// PublicCodexTasteArchive serves the open-source MIT `gpt-with-taste.tgz` bundle
// from `<packDir>/codex/gpt-with-taste.tgz` with os.OpenRoot confinement so
// campus/domestic Codex users can install without direct GitHub connectivity.
func (s *PortalService) PublicCodexTasteArchive() (*SkillArchiveResult, error) {
	dir := s.portalLab.resolveCodexDir()
	if dir == "" {
		return nil, ErrSkillNotFound
	}
	raw, _, err := readConfinedRegularFile(dir, "gpt-with-taste.tgz", maxBasePackCompressedBytes)
	if err != nil {
		return nil, ErrSkillNotFound
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	return &SkillArchiveResult{
		Slug:      "gpt-with-taste",
		Bytes:     raw,
		SHA256:    digest,
		SizeBytes: int64(len(raw)),
		ETag:      `"sha256-` + digest[:32] + `"`,
	}, nil
}

func readConfinedRegularFile(dir, filename string, maxBytes int64) ([]byte, os.FileInfo, error) {
	if filename == "" || strings.ContainsAny(filename, `/\`) || filename == "." || filename == ".." {
		return nil, nil, ErrSkillNotFound
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	f, err := root.Open(filename)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxBytes {
		return nil, nil, ErrSkillNotFound
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, nil, ErrSkillNotFound
	}
	return raw, st, nil
}

func statConfinedRegularFile(dir, filename string) (os.FileInfo, error) {
	if filename == "" || strings.ContainsAny(filename, `/\`) || filename == "." || filename == ".." {
		return nil, ErrSkillNotFound
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	st, err := root.Stat(filename)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, ErrSkillNotFound
	}
	return st, nil
}

func (s *PortalService) loadSkillShelfSnapshot() (*skillShelfSnapshot, error) {
	dir := s.portalLab.resolveSkillsDir()
	if dir == "" {
		return nil, nil
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	resolvedDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	st, err := statConfinedRegularFile(resolvedDir, "index.json")
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, ErrSkillNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if st.Size() > maxSkillIndexBytes {
		return nil, nil
	}

	origin := s.portalLab.EffectivePublicOrigin()

	cache := s.skillsCache
	if cache != nil {
		cache.mu.RLock()
		if cache.snapshot != nil &&
			cache.snapshot.dir == resolvedDir &&
			cache.snapshot.mtimeNano == st.ModTime().UnixNano() &&
			cache.snapshot.size == st.Size() {
			if s.skillArchivesFreshLocked(resolvedDir, cache) {
				snap := cache.snapshot
				cache.mu.RUnlock()
				return snap, nil
			}
		}
		cache.mu.RUnlock()
	}

	raw, idxStat, err := readConfinedRegularFile(resolvedDir, "index.json", maxSkillIndexBytes)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, ErrSkillNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var entries []skillIndexRawEntry
	var wrapped skillIndexFile
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Skills != nil {
		entries = wrapped.Skills
	} else {
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("parse skills index.json: %w", err)
		}
	}

	items := make([]*objects.PortalSkillItem, 0, len(entries))
	bySlug := make(map[string]*objects.PortalSkillItem, len(entries))
	seenListed := make(map[string]struct{}, len(entries))
	archiveMeta := make(map[string]cachedSkillArchive, len(entries))

	for _, e := range entries {
		slug := strings.TrimSpace(e.Slug)
		if !canonicalSkillSlugRe.MatchString(slug) {
			continue
		}
		if _, dup := seenListed[slug]; dup {
			continue
		}
		seenListed[slug] = struct{}{}

		// Track every listed slug (including missing/invalid archives) so adding
		// or fixing an archive file on disk triggers hot-reload without touching index.json.
		tgzBytes, tst, readErr := readConfinedRegularFile(resolvedDir, slug+".tgz", maxBasePackCompressedBytes)
		if readErr != nil {
			archiveMeta[slug] = cachedSkillArchive{exists: false, size: -1}
			continue
		}
		sum := sha256.Sum256(tgzBytes)
		computedHash := hex.EncodeToString(sum[:])
		archiveMeta[slug] = cachedSkillArchive{
			exists:    true,
			mtimeNano: tst.ModTime().UnixNano(),
			size:      tst.Size(),
			sha256:    computedHash,
		}
		if expected := strings.TrimSpace(e.SHA256); expected != "" && !strings.EqualFold(expected, computedHash) {
			continue
		}

		name := strings.TrimSpace(e.Name)
		if name == "" {
			name = strings.TrimSpace(e.Title)
		}
		if name == "" {
			name = slug
		}
		category := strings.TrimSpace(e.CategoryLabel)
		if category == "" {
			category = strings.TrimSpace(e.Category)
		}
		summary := strings.TrimSpace(e.Summary)
		if summary == "" {
			summary = strings.TrimSpace(e.Description)
		}
		tags := append([]string(nil), e.Tags...)
		if len(tags) == 0 {
			if e.Featured {
				tags = append(tags, "推荐")
			}
			if len(e.RequiresAxonResources) > 0 {
				tags = append(tags, "网关免配直连")
			}
		}
		if tags == nil {
			tags = []string{}
		}
		downloadURL := origin + "/api/skills/" + slug + ".tgz"
		aiPrompt := strings.TrimSpace(e.AIInstallPrompt)
		if aiPrompt == "" {
			aiPrompt = strings.TrimSpace(e.InstallPrompt)
		}
		if aiPrompt != "" {
			if origin != DefaultPortalDataOrigin {
				aiPrompt = strings.ReplaceAll(aiPrompt, DefaultPortalDataOrigin+"/api/skills/", origin+"/api/skills/")
				aiPrompt = strings.ReplaceAll(aiPrompt, DefaultPortalDataOrigin+"/skills", origin+"/skills")
			}
			if origin != DefaultPortalPublicOrigin {
				aiPrompt = strings.ReplaceAll(aiPrompt, DefaultPortalPublicOrigin, origin)
			}
		}
		if aiPrompt == "" {
			aiPrompt = fmt.Sprintf("请帮我下载并安装课题组技能 `%s`（包地址：%s ，SHA256：`%s`），校验哈希无误后解压到我的个人 skills 目录（`~/.agents/skills/%s`）。", slug, downloadURL, computedHash, slug)
		}
		item := &objects.PortalSkillItem{
			Slug:            slug,
			Name:            name,
			Category:        category,
			Summary:         summary,
			Tags:            tags,
			Version:         strings.TrimSpace(e.Version),
			SHA256:          computedHash,
			SizeBytes:       int64(len(tgzBytes)),
			DownloadURL:     downloadURL,
			AIInstallPrompt: aiPrompt,
		}
		items = append(items, item)
		bySlug[slug] = item
	}

	encoded, _ := json.Marshal(items)
	sum := sha256.Sum256(encoded)
	snap := &skillShelfSnapshot{
		dir:       resolvedDir,
		mtimeNano: idxStat.ModTime().UnixNano(),
		size:      idxStat.Size(),
		items:     items,
		bySlug:    bySlug,
		etag:      `"sha256-` + hex.EncodeToString(sum[:])[:32] + `"`,
	}

	if cache != nil {
		cache.mu.Lock()
		cache.snapshot = snap
		cache.archives = archiveMeta
		cache.mu.Unlock()
	}
	return snap, nil
}

func (s *PortalService) skillArchivesFreshLocked(resolvedDir string, cache *skillShelfCache) bool {
	root, err := os.OpenRoot(resolvedDir)
	if err != nil {
		return false
	}
	defer root.Close()
	for slug, meta := range cache.archives {
		st, err := root.Stat(slug + ".tgz")
		if err != nil || !st.Mode().IsRegular() {
			if meta.exists {
				return false
			}
			continue
		}
		if !meta.exists || st.ModTime().UnixNano() != meta.mtimeNano || st.Size() != meta.size {
			return false
		}
	}
	return true
}
