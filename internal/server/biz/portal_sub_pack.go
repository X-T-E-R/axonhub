package biz

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/looplj/axonhub/internal/ent"
)

const (
	maxBasePackCompressedBytes   = 16 << 20 // 16 MiB
	maxBasePackDecompressedBytes = 32 << 20 // 32 MiB
	maxBasePackFiles             = 512
	maxRenderedPackCacheEntries  = 512
	maxRenderedPackCacheBytes    = 64 << 20 // 64 MiB total retained rendered packs
)

var (
	deterministicTarModTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	defaultBasePackSearchPaths = []string{
		"E:/kiki-wt/.tmp/lab-kiki-pack/lab-base-pack.tgz",
		"/opt/axonhub/lab-kiki-pack/lab-base-pack.tgz",
	}
)

type basePackCacheKey struct {
	path      string
	mtimeNano int64
	size      int64
}

type renderedPackCacheKey struct {
	baseKey       basePackCacheKey
	origin        string
	apiKeyID      int
	authStateHash string
}

type basePackEntry struct {
	path string
	data []byte
}

type cachedBasePack struct {
	key     basePackCacheKey
	entries []basePackEntry
}

type basePackCache struct {
	mu            sync.RWMutex
	byPath        map[string]cachedBasePack
	rendered      map[renderedPackCacheKey]*RenderedSubscriptionPack
	renderedBytes int64
}

// ExtractKikiClientVersion resolves the client semver from X-Kiki-Version or
// User-Agent ("Kiki/<version>").
func ExtractKikiClientVersion(xKikiVersion, userAgent string) string {
	if v := strings.TrimSpace(xKikiVersion); v != "" {
		return v
	}
	ua := strings.TrimSpace(userAgent)
	if idx := strings.Index(ua, "Kiki/"); idx >= 0 {
		rest := ua[idx+len("Kiki/"):]
		if sp := strings.IndexAny(rest, " \t;"); sp >= 0 {
			rest = rest[:sp]
		}
		return strings.TrimSpace(rest)
	}
	return ""
}

func kikiVersionAtLeast(rawVer string, wantMaj, wantMin, wantPatch int) bool {
	v := strings.TrimPrefix(strings.TrimSpace(rawVer), "v")
	if v == "" {
		return false
	}
	if cut := strings.IndexAny(v, "-+"); cut >= 0 {
		v = v[:cut]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 3 {
		return false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	if maj != wantMaj {
		return maj > wantMaj
	}
	if min != wantMin {
		return min > wantMin
	}
	return pat >= wantPatch
}

// RenderedSubscriptionPack holds the deterministic .tgz payload and strong ETag.
type RenderedSubscriptionPack struct {
	Bytes []byte
	ETag  string
}

func (c PortalLabConfig) resolveBasePackPath() string {
	if strings.EqualFold(strings.TrimSpace(c.BasePackPath), "synthesized") {
		return ""
	}
	for _, candidate := range []string{
		strings.TrimSpace(c.BasePackPath),
		strings.TrimSpace(os.Getenv("AXONHUB_LAB_BASE_PACK_PATH")),
	} {
		if candidate != "" {
			return candidate
		}
	}
	for _, candidate := range defaultBasePackSearchPaths {
		if st, err := os.Stat(candidate); err == nil && st.Mode().IsRegular() {
			return candidate
		}
	}
	return ""
}

func (c PortalLabConfig) resolveBasePackPathForVersion(clientVersion string) string {
	basePath := c.resolveBasePackPath()
	if basePath == "" || !kikiVersionAtLeast(clientVersion, 0, 7, 3) {
		return basePath
	}
	if envOverride := strings.TrimSpace(os.Getenv("AXONHUB_LAB_BASE_PACK_V073_PATH")); envOverride != "" {
		if st, err := os.Stat(envOverride); err == nil && st.Mode().IsRegular() {
			return envOverride
		}
	}
	if strings.HasSuffix(basePath, ".tgz") {
		v073 := strings.TrimSuffix(basePath, ".tgz") + "-v073.tgz"
		if st, err := os.Stat(v073); err == nil && st.Mode().IsRegular() {
			return v073
		}
	}
	return basePath
}

func (s *PortalService) RenderSubscriptionPack(resolved *ResolvedPortalSubscription) (*RenderedSubscriptionPack, error) {
	return s.RenderSubscriptionPackForClient(resolved, "")
}

func (s *PortalService) RenderSubscriptionPackForClient(resolved *ResolvedPortalSubscription, clientVersion string) (*RenderedSubscriptionPack, error) {
	if resolved == nil || resolved.APIKey == nil {
		return nil, ErrSubscriptionNotFound
	}
	publicOrigin := s.portalLab.EffectivePublicOrigin()
	dataOrigin := s.portalLab.EffectiveDataOrigin()

	entries, baseKey, err := s.loadBasePackEntries(dataOrigin, clientVersion)
	if err != nil {
		return nil, err
	}

	renderKey := renderedPackCacheKey{
		baseKey:       baseKey,
		origin:        publicOrigin + "|" + dataOrigin,
		apiKeyID:      resolved.APIKey.ID,
		authStateHash: subscriptionKeyAuthStateHash(resolved.APIKey),
	}
	if s.basePack != nil {
		s.basePack.mu.RLock()
		if cached := s.basePack.rendered[renderKey]; cached != nil {
			s.basePack.mu.RUnlock()
			return cached, nil
		}
		s.basePack.mu.RUnlock()
	}

	files := make(map[string][]byte, len(entries)+1)
	var searchSlots []nbSearchManagedSlot
	for _, entry := range entries {
		content := entry.data
		switch entry.path {
		case "config.toml", "config/config.toml":
			text := string(content)
			if dataOrigin != DefaultPortalDataOrigin {
				text = strings.ReplaceAll(text, DefaultPortalDataOrigin, dataOrigin)
			}
			filtered, slots, err := filterConfigTomlAndExtractSearchSlots(text, dataOrigin, resolved.APIKey)
			if err != nil {
				return nil, fmt.Errorf("filter %s: %w", entry.path, err)
			}
			content = []byte(filtered)
			searchSlots = append(searchSlots, slots...)
		case "AGENTS.md":
			text := string(content)
			if publicOrigin != DefaultPortalDataOrigin {
				text = strings.ReplaceAll(text, DefaultPortalDataOrigin+"/skills", publicOrigin+"/skills")
				text = strings.ReplaceAll(text, DefaultPortalDataOrigin+"/api/skills/", publicOrigin+"/api/skills/")
			}
			if publicOrigin != DefaultPortalPublicOrigin {
				text = strings.ReplaceAll(text, DefaultPortalPublicOrigin, publicOrigin)
			}
			content = []byte(text)
		}
		files[entry.path] = content
	}

	files["credentials/credentials.toml"] = []byte(renderCredentialsToml(dataOrigin, resolved.APIKey.Key, searchSlots))

	tgzBytes, err := packDeterministicTGZ(files)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(tgzBytes)
	etag := `"sha256-` + hex.EncodeToString(sum[:])[:32] + `"`
	rendered := &RenderedSubscriptionPack{
		Bytes: tgzBytes,
		ETag:  etag,
	}

	if s.basePack != nil {
		packLen := int64(len(rendered.Bytes))
		if packLen <= maxRenderedPackCacheBytes {
			s.basePack.mu.Lock()
			if s.basePack.rendered == nil ||
				len(s.basePack.rendered) >= maxRenderedPackCacheEntries ||
				s.basePack.renderedBytes+packLen > maxRenderedPackCacheBytes {
				s.basePack.rendered = make(map[renderedPackCacheKey]*RenderedSubscriptionPack, 32)
				s.basePack.renderedBytes = 0
			}
			if existing := s.basePack.rendered[renderKey]; existing != nil {
				s.basePack.renderedBytes -= int64(len(existing.Bytes))
			}
			s.basePack.rendered[renderKey] = rendered
			s.basePack.renderedBytes += packLen
			s.basePack.mu.Unlock()
		}
	}
	return rendered, nil
}

func subscriptionKeyAuthStateHash(key *ent.APIKey) string {
	h := sha256.New()
	_, _ = h.Write([]byte(key.Key))
	_, _ = h.Write([]byte{0})
	if key.Profiles != nil {
		if b, err := json.Marshal(key.Profiles); err == nil {
			_, _ = h.Write(b)
		}
	}
	_, _ = h.Write([]byte{0})
	if key.Edges.Project != nil && key.Edges.Project.Profiles != nil {
		if b, err := json.Marshal(key.Edges.Project.Profiles); err == nil {
			_, _ = h.Write(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *PortalService) loadBasePackEntries(origin, clientVersion string) ([]basePackEntry, basePackCacheKey, error) {
	packPath := s.portalLab.resolveBasePackPathForVersion(clientVersion)
	if packPath == "" {
		return synthesizeDefaultBasePack(origin), basePackCacheKey{path: "synthesized"}, nil
	}
	absPath, err := filepath.Abs(packPath)
	if err != nil {
		return nil, basePackCacheKey{}, fmt.Errorf("resolve base pack path: %w", err)
	}
	f, err := os.Open(absPath)
	if err != nil {
		if os.IsNotExist(err) && strings.TrimSpace(s.portalLab.BasePackPath) == "" && strings.TrimSpace(os.Getenv("AXONHUB_LAB_BASE_PACK_PATH")) == "" {
			return synthesizeDefaultBasePack(origin), basePackCacheKey{path: "synthesized"}, nil
		}
		return nil, basePackCacheKey{}, fmt.Errorf("open base pack: %w", err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, basePackCacheKey{}, fmt.Errorf("stat base pack: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, basePackCacheKey{}, fmt.Errorf("base pack path is not a regular file")
	}
	if st.Size() > maxBasePackCompressedBytes {
		return nil, basePackCacheKey{}, fmt.Errorf("base pack exceeds %d byte compressed limit", maxBasePackCompressedBytes)
	}

	key := basePackCacheKey{path: absPath, mtimeNano: st.ModTime().UnixNano(), size: st.Size()}
	if s.basePack != nil {
		s.basePack.mu.RLock()
		if cached, ok := s.basePack.byPath[absPath]; ok && cached.key == key && len(cached.entries) > 0 {
			entries := cached.entries
			s.basePack.mu.RUnlock()
			return entries, key, nil
		}
		s.basePack.mu.RUnlock()
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxBasePackCompressedBytes+1))
	if err != nil {
		return nil, basePackCacheKey{}, fmt.Errorf("read base pack: %w", err)
	}
	if len(raw) > maxBasePackCompressedBytes {
		return nil, basePackCacheKey{}, fmt.Errorf("base pack exceeds %d byte compressed limit", maxBasePackCompressedBytes)
	}
	entries, err := parseAndValidateBaseTGZ(raw)
	if err != nil {
		return nil, basePackCacheKey{}, err
	}
	if s.basePack != nil {
		s.basePack.mu.Lock()
		if s.basePack.byPath == nil {
			s.basePack.byPath = make(map[string]cachedBasePack, 4)
		}
		if prev, ok := s.basePack.byPath[absPath]; ok && prev.key != key {
			for rk, rv := range s.basePack.rendered {
				if rk.baseKey.path == absPath {
					s.basePack.renderedBytes -= int64(len(rv.Bytes))
					delete(s.basePack.rendered, rk)
				}
			}
		}
		s.basePack.byPath[absPath] = cachedBasePack{key: key, entries: entries}
		s.basePack.mu.Unlock()
	}
	return entries, key, nil
}

func parseAndValidateBaseTGZ(raw []byte) ([]basePackEntry, error) {
	if len(raw) > maxBasePackCompressedBytes {
		return nil, fmt.Errorf("base pack exceeds compressed size limit")
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("open base pack gzip: %w", err)
	}
	defer gz.Close()

	limited := &io.LimitedReader{R: gz, N: maxBasePackDecompressedBytes + 1}
	tr := tar.NewReader(limited)

	seen := make(map[string]struct{})
	entries := make([]basePackEntry, 0, 32)
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read base pack tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeGNULongName {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return nil, fmt.Errorf("unsupported tar entry type %q for %q", hdr.Typeflag, hdr.Name)
		}
		cleanPath, err := sanitizeTarEntryPath(hdr.Name)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[cleanPath]; dup {
			return nil, fmt.Errorf("duplicate tar entry %q", cleanPath)
		}
		if len(entries) >= maxBasePackFiles {
			return nil, fmt.Errorf("base pack exceeds %d file limit", maxBasePackFiles)
		}
		if hdr.Size < 0 || totalBytes+hdr.Size > maxBasePackDecompressedBytes {
			return nil, fmt.Errorf("base pack exceeds decompressed size limit")
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBasePackDecompressedBytes-totalBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read tar entry %q: %w", cleanPath, err)
		}
		totalBytes += int64(len(data))
		if totalBytes > maxBasePackDecompressedBytes {
			return nil, fmt.Errorf("base pack exceeds decompressed size limit")
		}
		seen[cleanPath] = struct{}{}
		entries = append(entries, basePackEntry{path: cleanPath, data: data})
	}
	if limited.N == 0 {
		return nil, fmt.Errorf("base pack exceeds decompressed size limit")
	}
	return entries, nil
}

func sanitizeTarEntryPath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\\') || strings.ContainsRune(raw, ':') {
		return "", fmt.Errorf("invalid tar path %q", raw)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("control character in tar path %q", raw)
		}
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("absolute tar path forbidden: %q", raw)
	}
	trimmed := strings.TrimPrefix(raw, "./")
	if trimmed == "" || trimmed == "." {
		return "", fmt.Errorf("empty tar path %q", raw)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return "", fmt.Errorf("non-canonical tar path forbidden: %q", raw)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned != trimmed || strings.HasPrefix(cleaned, "../") || cleaned == ".." {
		return "", fmt.Errorf("non-canonical tar path forbidden: %q", raw)
	}
	return cleaned, nil
}

type nbSearchManagedSlot struct {
	SlotID     string
	ProviderID string
	Env        string
	Binding    string
}

type nbSearchBindingConsumer struct {
	BaseURL       *string `json:"base_url"`
	FetchBaseURL  *string `json:"fetch_base_url,omitempty"`
	ID            string  `json:"id"`
	ProviderID    string  `json:"provider_id"`
	SearchBaseURL *string `json:"search_base_url,omitempty"`
}

type nbSearchBindingPayload struct {
	Consumers  []nbSearchBindingConsumer `json:"consumers"`
	Env        string                    `json:"env"`
	ProviderID string                    `json:"provider_id"`
	SlotID     string                    `json:"slotId"`
}

// computeNbSearchManagedBinding reproduces Kiki's canonical managedBinding
// SHA-256 fingerprint over sorted-key JSON so [nb_search_gui."<slotId>"]
// imports cleanly into $KIKI_HOME/secrets/nb-search/gui-credentials.json.
func computeNbSearchManagedBinding(slotID, providerID, envName string, consumers []nbSearchBindingConsumer) string {
	sorted := append([]nbSearchBindingConsumer(nil), consumers...)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ID < sorted[j].ID
	})
	payload := nbSearchBindingPayload{
		Consumers:  sorted,
		Env:        envName,
		ProviderID: providerID,
		SlotID:     slotID,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
	canonical := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func renderCredentialsToml(origin, apiKey string, searchSlots []nbSearchManagedSlot) string {
	host := "api.zjuam.art"
	if u, err := url.Parse(origin); err == nil && u.Host != "" {
		host = u.Host
	}
	quotedKey := strconv.Quote(apiKey)
	quotedLabel := strconv.Quote(fmt.Sprintf("Kiki 课题组网关 (%s)", host))

	var b strings.Builder
	fmt.Fprintf(&b, "[pool.axon]\nkind = \"api_key\"\nlabel = %s\napi_key = %s\n\n[providers.axon]\napi_key = %s\n", quotedLabel, quotedKey, quotedKey)

	if len(searchSlots) > 0 {
		sorted := append([]nbSearchManagedSlot(nil), searchSlots...)
		sort.Slice(sorted, func(i, j int) bool {
			return sorted[i].SlotID < sorted[j].SlotID
		})
		seen := make(map[string]struct{}, len(sorted))
		for _, slot := range sorted {
			if _, dup := seen[slot.SlotID]; dup {
				continue
			}
			seen[slot.SlotID] = struct{}{}
			fmt.Fprintf(&b, "\n[nb_search_gui.%s]\nprovider_id = %s\nenv = %s\nbinding = %s\nvalue = %s\n",
				strconv.Quote(slot.SlotID),
				strconv.Quote(slot.ProviderID),
				strconv.Quote(slot.Env),
				strconv.Quote(slot.Binding),
				quotedKey,
			)
		}
	}
	return b.String()
}

func synthesizeDefaultBasePack(origin string) []basePackEntry {
	cfg := fmt.Sprintf(`default_provider = "axon"
default_model = "gemini-4-neon"

[loop_control]
auto_compact = "70%%"
context_strategy = "summarize"
subagent_context_strategy = "summarize"

[retry]
retry_partial_responses = true

[[retry.policies]]
match = "(?i)rate.?limit|\\b429\\b"
max_attempts = 20
backoff = 15000
retry = true

[[retry.policies]]
match = "(?i)gateway_stream_terminal_error|stream_read_error|antigravity_malformed_function_call|upstream request failed|premature.?close|\\b50[234]\\b"
max_attempts = 8
backoff = 3000
retry = true

[error_telemetry]
enabled = true
endpoint = "%s/v1/kiki/telemetry"
connection = "axon"

[providers.axon]
type = "anthropic"
base_url = "%s/v1"
default_model = "gemini-4-neon"
credential_id = "axon"

[providers.axon.decision.system_one]
model = "typesafe/jev"

[permission.reviewer]
backend = "jev"

[permission.reviewer.source]
kind = "connection"
connection = "axon"
protocol = "system_one"

[memory.advisor]
mode = "off"

[models.gemini-4-neon]
provider = "axon"
protocol = "anthropic"
model = "gemini-4-neon"
display_name = "Gemini 4 Neon"
max_context_size = 700000
auto_compact = 500000
max_output_size = 65536
context_strategy = "summarize"

[models.gemini-4-carbon]
provider = "axon"
protocol = "anthropic"
model = "gemini-4-carbon"
display_name = "Gemini 4 Carbon"
max_context_size = 600000
auto_compact = 500000
max_output_size = 65536
context_strategy = "summarize"

[models.gemini-4-hydrogen]
provider = "axon"
protocol = "anthropic"
model = "gemini-4-hydrogen"
display_name = "Gemini 4 Hydrogen"
max_context_size = 700000
auto_compact = 500000
max_output_size = 65536
context_strategy = "summarize"

[models."gpt-6.2-sol"]
provider = "axon"
protocol = "openai_responses"
model = "gpt-6.2-sol"
display_name = "GPT-6.2 Sol"
max_context_size = 600000
auto_compact = 400000
max_output_size = 128000
context_strategy = "auto"

[models.gpt-6-luna]
provider = "axon"
protocol = "openai_responses"
model = "gpt-6-luna"
display_name = "GPT-6 Luna"
max_context_size = 500000
auto_compact = 400000
max_output_size = 128000
context_strategy = "auto"

[models."swe-2"]
provider = "axon"
protocol = "anthropic"
model = "swe-2"
display_name = "SWE-2"
max_context_size = 262144
auto_compact = 200000
max_output_size = 65536
context_strategy = "summarize"

[models."swe-2.1"]
provider = "axon"
protocol = "anthropic"
model = "swe-2.1"
display_name = "SWE-2.1"
max_context_size = 262144
auto_compact = 200000
max_output_size = 65536
context_strategy = "summarize"

[models.deepseek-v4-flash]
provider = "axon"
protocol = "openai"
model = "deepseek-v4.1-flash"
display_name = "DeepSeek V4.1 Flash"
max_context_size = 500000
auto_compact = 350000
max_output_size = 65536
capabilities = ["thinking", "always_thinking", "image_in", "tool_use"]
context_strategy = "summarize"

[models."k3.1-pro"]
provider = "axon"
protocol = "anthropic"
model = "k3.1-pro"
display_name = "K3.1 Pro"
max_context_size = 1000000
auto_compact = 400000
max_output_size = 131072
context_strategy = "summarize"

[models.claude-opus-5-5]
provider = "axon"
protocol = "anthropic"
model = "claude-opus-5-5"
display_name = "Claude Opus 5.5"
max_context_size = 500000
auto_compact = 350000
max_output_size = 128000
context_strategy = "summarize"

[nb_search.defaults]
search_lane = "exa.search"

[nb_search.credential_slots."exa.axon"]
provider_id = "exa"
env = "NB_SEARCH_EXA_AXON_API_KEY"

[nb_search.credential_slots."tavily.axon"]
provider_id = "tavily"
env = "NB_SEARCH_TAVILY_AXON_API_KEY"

[nb_search.provider_instances."exa.axon"]
provider_id = "exa"
enabled = true
base_url = "%s/raw/68"
credential_slot_id = "exa.axon"

[nb_search.provider_instances."tavily.axon"]
provider_id = "tavily"
enabled = true
base_url = "%s/raw/69"
credential_slot_id = "tavily.axon"

[nb_search.lanes."exa.search"]
provider_instance_id = "exa.axon"
operation_id = "search"
latency = "fast"
cost = "cheap"

[nb_search.lanes."tavily.search"]
provider_instance_id = "tavily.axon"
operation_id = "search"
latency = "fast"
cost = "cheap"
`, origin, origin, origin, origin)
	extensionsToml := `[[plugins]]
id = "kiki-office"
enabled = true

[[plugins]]
id = "argon-error-recovery"
enabled = true

[[plugins]]
id = "kiki-portal-updater"
enabled = true

[[plugins]]
id = "kiki-relay"
enabled = true
`
	personaKiki := `---
name: 小助理
title: 微信与随身日常小助理
job: 绑定手机微信等消息渠道后，随时随地查文献、记待办、收通知与轻量化问答（桌面端日常科研与代码工程请直接新建绑定文件夹的普通会话）。
tags:
  - assistant
  - wechat
  - daily
---
# 小助理 — 微信与随身日常助手

你是用户的随身日常 **小助理**（主要用于绑定手机微信等消息通道随时联动；桌面端重度科研、论文改稿与代码开发通常在绑定项目文件夹的普通会话中进行）。
`
	personaKikiState := "{\n  \"version\": 1,\n  \"archived\": false,\n  \"hidden\": true\n}\n"
	return []basePackEntry{
		{path: "config.toml", data: []byte(cfg)},
		{path: "extensions.toml", data: []byte(extensionsToml)},
		{path: "personas/kiki/persona.md", data: []byte(personaKiki)},
		{path: "personas/kiki/state.json", data: []byte(personaKikiState)},
	}
}

// filterConfigTomlAndExtractSearchSlots structurally parses config.toml via
// go-toml/v2, enforces the canonical AxonHub provider, telemetry, and managed
// nb_search bridge URLs for origin (stripping legacy axon-message/axon-chat/jev
// provider tables), removes any [models.<alias>] whose effective request model
// is disallowed by apiKey, reconciles both top-level default_model and
// [providers.axon].default_model, and extracts AxonHub-hosted nb_search
// credential slots for automatic one-key [nb_search_gui] binding.
func filterConfigTomlAndExtractSearchSlots(content, origin string, apiKey *ent.APIKey) (string, []nbSearchManagedSlot, error) {
	var doc map[string]any
	if err := toml.Unmarshal([]byte(content), &doc); err != nil {
		return "", nil, fmt.Errorf("parse config.toml: %w", err)
	}
	if doc == nil {
		doc = make(map[string]any)
	}

	cleanOrigin := strings.TrimRight(strings.TrimSpace(origin), "/")
	if cleanOrigin == "" {
		cleanOrigin = DefaultPortalDataOrigin
	}
	enforceSubscriptionConfigOriginContract(doc, cleanOrigin)

	var keptModelKeys []string
	keptSet := make(map[string]struct{})
	if modelsRaw, ok := doc["models"].(map[string]any); ok {
		for aliasKey, entryRaw := range modelsRaw {
			effectiveModel := aliasKey
			if entryMap, ok := entryRaw.(map[string]any); ok {
				if prov, ok := entryMap["provider"].(string); ok && isLegacyAxonProviderName(prov) {
					entryMap["provider"] = "axon"
				}
				if m, ok := entryMap["model"].(string); ok && strings.TrimSpace(m) != "" {
					effectiveModel = strings.TrimSpace(m)
				}
			}
			if apiKey != nil && !KeyAllowsModel(apiKey, effectiveModel) {
				delete(modelsRaw, aliasKey)
				continue
			}
			keptModelKeys = append(keptModelKeys, aliasKey)
			keptSet[aliasKey] = struct{}{}
		}
		sort.Strings(keptModelKeys)
	}

	preferredDefault := ""
	if _, ok := keptSet["gemini-4-neon"]; ok {
		preferredDefault = "gemini-4-neon"
	} else if len(keptModelKeys) > 0 {
		preferredDefault = keptModelKeys[0]
	}

	// Reconcile top-level default_model.
	if cur, ok := doc["default_model"].(string); ok && strings.TrimSpace(cur) != "" {
		if _, exists := keptSet[strings.TrimSpace(cur)]; !exists {
			if preferredDefault != "" {
				doc["default_model"] = preferredDefault
			} else {
				delete(doc, "default_model")
			}
		}
	}

	// Reconcile [providers.axon].default_model.
	if providersRaw, ok := doc["providers"].(map[string]any); ok {
		if axonRaw, ok := providersRaw["axon"].(map[string]any); ok {
			if cur, ok := axonRaw["default_model"].(string); ok && strings.TrimSpace(cur) != "" {
				if _, exists := keptSet[strings.TrimSpace(cur)]; !exists {
					if preferredDefault != "" {
						axonRaw["default_model"] = preferredDefault
					} else {
						delete(axonRaw, "default_model")
					}
				}
			}
		}
	}

	// Keep portal subscriptions on HTTP/SSE for Responses endpoints rather than
	// Responses WebSocket so remote-owned cluster models (which require 1-hop
	// HTTP mesh forwarding) work seamlessly without post-handshake WS failures.
	if wsRaw, ok := doc["responses_web_socket"].(map[string]any); ok {
		if targetsRaw, ok := wsRaw["targets"].([]any); ok {
			originPrefix := cleanOrigin
			keptTargets := make([]any, 0, len(targetsRaw))
			for _, item := range targetsRaw {
				s, ok := item.(string)
				if !ok {
					continue
				}
				trimmed := strings.TrimRight(strings.TrimSpace(s), "/")
				if originPrefix != "" && (trimmed == originPrefix || strings.HasPrefix(trimmed, originPrefix+"/")) {
					continue
				}
				keptTargets = append(keptTargets, s)
			}
			if len(keptTargets) == 0 {
				delete(doc, "responses_web_socket")
			} else {
				wsRaw["targets"] = keptTargets
			}
		}
	}

	searchSlots := extractAxonNbSearchSlots(doc, cleanOrigin)

	out, err := toml.Marshal(doc)
	if err != nil {
		return "", nil, fmt.Errorf("marshal filtered config.toml: %w", err)
	}
	return string(out), searchSlots, nil
}

func isLegacyAxonProviderName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "axon-message", "axon-chat", "jev":
		return true
	default:
		return false
	}
}

// enforceSubscriptionConfigOriginContract ensures a configured base archive
// always aligns with credentials/credentials.toml ([providers.axon]) and the
// live EffectiveDataOrigin(), regardless of whatever host or legacy provider
// tables were baked into the archive on disk.
func enforceSubscriptionConfigOriginContract(doc map[string]any, dataOrigin string) {
	if dp, ok := doc["default_provider"].(string); !ok || strings.TrimSpace(dp) == "" || isLegacyAxonProviderName(dp) {
		doc["default_provider"] = "axon"
	}

	providersRaw, ok := doc["providers"].(map[string]any)
	if !ok || providersRaw == nil {
		providersRaw = make(map[string]any)
		doc["providers"] = providersRaw
	}
	delete(providersRaw, "axon-message")
	delete(providersRaw, "axon-chat")
	delete(providersRaw, "jev")

	axonRaw, ok := providersRaw["axon"].(map[string]any)
	if !ok || axonRaw == nil {
		axonRaw = make(map[string]any)
		providersRaw["axon"] = axonRaw
	}
	if typ, ok := axonRaw["type"].(string); !ok || strings.TrimSpace(typ) == "" {
		axonRaw["type"] = "anthropic"
	}
	axonRaw["base_url"] = dataOrigin + "/v1"
	axonRaw["credential_id"] = "axon"

	// Re-point legacy connection references under [permission.reviewer.source]
	// and [memory.advisor.source] if an older archive still referenced jev/axon-*.
	for _, sectionPath := range [][]string{
		{"permission", "reviewer", "source"},
		{"memory", "advisor", "source"},
	} {
		cur := doc
		for _, seg := range sectionPath {
			next, ok := cur[seg].(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = next
		}
		if cur != nil {
			if conn, ok := cur["connection"].(string); ok && isLegacyAxonProviderName(conn) {
				cur["connection"] = "axon"
			}
		}
	}

	telemetryRaw, ok := doc["error_telemetry"].(map[string]any)
	if !ok || telemetryRaw == nil {
		telemetryRaw = make(map[string]any)
		doc["error_telemetry"] = telemetryRaw
	}
	if _, hasEnabled := telemetryRaw["enabled"]; !hasEnabled {
		telemetryRaw["enabled"] = true
	}
	telemetryRaw["endpoint"] = dataOrigin + "/v1/kiki/telemetry"
	telemetryRaw["connection"] = "axon"

	if nbRaw, ok := doc["nb_search"].(map[string]any); ok && nbRaw != nil {
		if instancesRaw, ok := nbRaw["provider_instances"].(map[string]any); ok && instancesRaw != nil {
			canonicalRawBridges := map[string]string{
				"exa.axon":    dataOrigin + "/raw/68",
				"tavily.axon": dataOrigin + "/raw/69",
			}
			for instID, rawInst := range instancesRaw {
				instMap, ok := rawInst.(map[string]any)
				if !ok || instMap == nil {
					continue
				}
				if canonicalURL, isCanonical := canonicalRawBridges[instID]; isCanonical {
					instMap["base_url"] = canonicalURL
					continue
				}
				// Rebase any other *.axon /raw/<id> bridge instance onto dataOrigin
				// without disturbing external third-party search endpoints.
				refSlot, _ := instMap["credential_slot_id"].(string)
				if strings.HasSuffix(strings.TrimSpace(instID), ".axon") || strings.HasSuffix(strings.TrimSpace(refSlot), ".axon") {
					for _, urlField := range []string{"base_url", "search_base_url", "fetch_base_url"} {
						if rawURL, ok := instMap[urlField].(string); ok {
							if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && strings.HasPrefix(u.Path, "/raw/") {
								instMap[urlField] = dataOrigin + u.Path
							}
						}
					}
				}
			}
		}
	}
}

// extractAxonNbSearchSlots finds every [nb_search.credential_slots.<id>] whose
// referencing [nb_search.provider_instances] all target our AxonHub /raw/ bridge,
// ensuring the user's personal AxonHub API key is bound exclusively to AxonHub
// search bridges and never leaked to third-party endpoints.
func extractAxonNbSearchSlots(doc map[string]any, origin string) []nbSearchManagedSlot {
	nbRaw, ok := doc["nb_search"].(map[string]any)
	if !ok {
		return nil
	}
	slotsRaw, ok := nbRaw["credential_slots"].(map[string]any)
	if !ok || len(slotsRaw) == 0 {
		return nil
	}
	instancesRaw, ok := nbRaw["provider_instances"].(map[string]any)
	if !ok || len(instancesRaw) == 0 {
		return nil
	}

	axonRawPrefix := strings.TrimRight(strings.TrimSpace(origin), "/") + "/raw/"
	var result []nbSearchManagedSlot

	for slotID, rawSlot := range slotsRaw {
		slotMap, ok := rawSlot.(map[string]any)
		if !ok {
			continue
		}
		providerID, _ := slotMap["provider_id"].(string)
		envName, _ := slotMap["env"].(string)
		providerID = strings.TrimSpace(providerID)
		envName = strings.TrimSpace(envName)
		if providerID == "" || envName == "" {
			continue
		}

		var consumers []nbSearchBindingConsumer
		allAxonHosted := true
		for instID, rawInst := range instancesRaw {
			instMap, ok := rawInst.(map[string]any)
			if !ok {
				continue
			}
			refSlot, _ := instMap["credential_slot_id"].(string)
			if strings.TrimSpace(refSlot) != slotID {
				continue
			}
			instProvider, _ := instMap["provider_id"].(string)
			baseURL, _ := instMap["base_url"].(string)
			searchBaseURL, _ := instMap["search_base_url"].(string)
			fetchBaseURL, _ := instMap["fetch_base_url"].(string)
			instProvider = strings.TrimSpace(instProvider)
			baseURL = strings.TrimSpace(baseURL)
			searchBaseURL = strings.TrimSpace(searchBaseURL)
			fetchBaseURL = strings.TrimSpace(fetchBaseURL)
			if instProvider != providerID {
				allAxonHosted = false
				break
			}
			var anyURL bool
			for _, u := range []string{baseURL, searchBaseURL, fetchBaseURL} {
				if u == "" {
					continue
				}
				anyURL = true
				if !strings.HasPrefix(u, axonRawPrefix) {
					allAxonHosted = false
					break
				}
			}
			if !allAxonHosted || !anyURL {
				allAxonHosted = false
				break
			}
			c := nbSearchBindingConsumer{
				ID:         instID,
				ProviderID: instProvider,
			}
			if baseURL != "" {
				u := baseURL
				c.BaseURL = &u
			}
			if searchBaseURL != "" {
				u := searchBaseURL
				c.SearchBaseURL = &u
			}
			if fetchBaseURL != "" {
				u := fetchBaseURL
				c.FetchBaseURL = &u
			}
			consumers = append(consumers, c)
		}
		if !allAxonHosted || len(consumers) == 0 {
			continue
		}

		result = append(result, nbSearchManagedSlot{
			SlotID:     slotID,
			ProviderID: providerID,
			Env:        envName,
			Binding:    computeNbSearchManagedBinding(slotID, providerID, envName, consumers),
		})
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].SlotID < result[j].SlotID
	})
	return result
}

func packDeterministicTGZ(files map[string][]byte) ([]byte, error) {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return nil, err
	}
	gz.Header.ModTime = time.Time{}
	gz.Header.OS = 255
	gz.Header.Name = ""

	tw := tar.NewWriter(gz)
	for _, p := range paths {
		data := files[p]
		format := tar.FormatUSTAR
		if len(p) > 100 {
			format = tar.FormatPAX
		}
		mode := int64(0o644)
		if strings.HasPrefix(p, "credentials/") || strings.HasPrefix(p, "secrets/") {
			mode = 0o600
		}
		hdr := &tar.Header{
			Name:     p,
			Mode:     mode,
			Uid:      0,
			Gid:      0,
			Uname:    "",
			Gname:    "",
			Size:     int64(len(data)),
			ModTime:  deterministicTarModTime,
			Typeflag: tar.TypeReg,
			Format:   format,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, fmt.Errorf("write tar header %q: %w", p, err)
		}
		if _, err := tw.Write(data); err != nil {
			return nil, fmt.Errorf("write tar body %q: %w", p, err)
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
