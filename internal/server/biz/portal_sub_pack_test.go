package biz

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
)

func TestSanitizeTarEntryPath_PortableWindowsAndPOSIX(t *testing.T) {
	valid := []string{"config.toml", "config/config.toml", "./AGENTS.md", "personas/kiki/persona.md"}
	for _, p := range valid {
		got, err := sanitizeTarEntryPath(p)
		require.NoError(t, err, p)
		require.NotEmpty(t, got)
	}

	invalid := []string{
		"",
		"/",
		"/etc/passwd",
		"../escape.txt",
		"a/../b",
		`a\b.txt`,
		"C:evil.txt",
		"C:/evil.txt",
		"file.txt:Zone.Identifier",
		"dir/trailingdot.",
		"dir/trailingspace ",
		"bad\x00name",
		"bad\nname",
	}
	for _, p := range invalid {
		_, err := sanitizeTarEntryPath(p)
		require.Error(t, err, "expected rejection for %q", p)
	}
}

func TestPortalRollingWindowAndAvailabilityProjection(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(2 * time.Hour)
	past := now.Add(-1 * time.Hour)
	ratio := 0.35

	// Verified rolling window maps to server-owned canonical label.
	k, lbl, ok := normalizePortalRollingWindow(objects.ChannelQuotaWindow{
		Key: "5h", Label: "Upstream Secret Label", UsageRatio: &ratio, ResetAt: &future,
	}, now)
	require.True(t, ok)
	require.Equal(t, "5h", k)
	require.Equal(t, "5h", lbl, "must never forward arbitrary upstream label")

	// Arbitrary upstream window key without duration format is dropped.
	_, _, ok = normalizePortalRollingWindow(objects.ChannelQuotaWindow{
		Key: "custom_wallet_bucket", Label: "Team USD", UsageRatio: &ratio, ResetAt: &future,
	}, now)
	require.False(t, ok)

	// Currency units and expired windows are dropped.
	_, _, ok = normalizePortalRollingWindow(objects.ChannelQuotaWindow{
		Key: "24h", Unit: "USD", UsageRatio: &ratio, ResetAt: &future,
	}, now)
	require.False(t, ok)
	_, _, ok = normalizePortalRollingWindow(objects.ChannelQuotaWindow{
		Key: "5h", UsageRatio: &ratio, ResetAt: &past,
	}, now)
	require.False(t, ok)

	// Availability keeps all-error and all-unknown pools distinct from healthy.
	require.Equal(t, "maintenance", deriveSeriesAvailability("", 2, []*ChannelQuotaOverview{
		{State: ChannelQuotaStateError},
		{State: ChannelQuotaStateError},
	}, nil))
	require.Equal(t, "unknown", deriveSeriesAvailability("", 1, []*ChannelQuotaOverview{
		{State: ChannelQuotaStateUnknown},
	}, nil))
	require.Equal(t, "healthy", deriveSeriesAvailability("", 1, []*ChannelQuotaOverview{
		{State: ChannelQuotaStateUnsupported},
	}, nil))
}

func TestRenderSubscriptionPack_OneKeySearchBindingAndPerfBudget(t *testing.T) {
	allowed := []string{"gemini-4-neon", "gpt-6.2-sol"}
	key := &ent.APIKey{
		ID:            42,
		Key:           "ah-dummy-test-subscription-key-0001",
		PortalManaged: true,
	}
	key.Edges.Project = &ent.Project{
		ID: 7,
		Profiles: &objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles:      []objects.ProjectProfile{{Name: "default", ModelIDs: &allowed}},
		},
	}

	// Ensure third-party external nb_search slots do NOT receive the personal AxonHub key,
	// and portal origin targets under [responses_web_socket] are stripped so remote-owned
	// Responses models use mesh-forwardable HTTP/SSE cleanly (F13).
	cfgWithExternal := `default_model = "gemini-4-neon"
[responses_web_socket]
targets = ["https://api.zjuam.art/v1"]
[models.gemini-4-neon]
model = "gemini-4-neon"
[nb_search.credential_slots."exa.axon"]
provider_id = "exa"
env = "NB_SEARCH_EXA_AXON_API_KEY"
[nb_search.credential_slots."ext.thirdparty"]
provider_id = "exa"
env = "NB_SEARCH_EXTERNAL_API_KEY"
[nb_search.provider_instances."exa.axon"]
provider_id = "exa"
base_url = "https://api.zjuam.art/raw/68"
credential_slot_id = "exa.axon"
[nb_search.provider_instances."ext.thirdparty"]
provider_id = "exa"
base_url = "https://api.exa.ai"
credential_slot_id = "ext.thirdparty"
`
	filteredCfg, slots, err := filterConfigTomlAndExtractSearchSlots(cfgWithExternal, "https://api.zjuam.art", key)
	require.NoError(t, err)
	require.NotContains(t, filteredCfg, "responses_web_socket", "portal origin must be stripped from responses_web_socket.targets")
	require.Len(t, slots, 1)
	require.Equal(t, "exa.axon", slots[0].SlotID)

	// Test full RenderSubscriptionPack against synthesized default pack + verify performance budget.
	svc := &PortalService{
		portalLab: PortalLabConfig{
			PublicOrigin: "https://api.zjuam.art",
			BasePackPath: "synthesized",
		},
		basePack: &basePackCache{},
	}
	resolved := &ResolvedPortalSubscription{APIKey: key}

	coldStart := time.Now()
	rendered, err := svc.RenderSubscriptionPack(resolved)
	coldDur := time.Since(coldStart)
	require.NoError(t, err)
	require.NotEmpty(t, rendered.Bytes)
	require.Less(t, coldDur, 50*time.Millisecond)

	warmStart := time.Now()
	rendered2, err := svc.RenderSubscriptionPack(resolved)
	warmDur := time.Since(warmStart)
	require.NoError(t, err)
	require.Equal(t, rendered.ETag, rendered2.ETag)
	require.Equal(t, rendered.Bytes, rendered2.Bytes)
	require.Less(t, warmDur, 5*time.Millisecond, "cached 304/repeat render must be sub-5ms")

	// Verify credentials/credentials.toml inside archive has 0600 mode and both nb_search_gui slots.
	gz, err := gzip.NewReader(bytes.NewReader(rendered.Bytes))
	require.NoError(t, err)
	defer gz.Close()
	tr := tar.NewReader(gz)
	var credsBody string
	var credsMode int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		if hdr.Name == "credentials/credentials.toml" {
			b, err := io.ReadAll(tr)
			require.NoError(t, err)
			credsBody = string(b)
			credsMode = hdr.Mode
		}
	}
	require.Equal(t, int64(0o600), credsMode)
	require.Contains(t, credsBody, `[nb_search_gui."exa.axon"]`)
	require.Contains(t, credsBody, `[nb_search_gui."tavily.axon"]`)

	// If local `kiki` CLI is installed, verify real `kiki space apply` imports our
	// rendered .tgz cleanly into a fresh Kiki home, populating both provider
	// credentials AND secrets/nb-search/gui-credentials.json with matching bindings!
	if kikiBin, lookErr := exec.LookPath("kiki"); lookErr == nil {
		tmp, err := os.MkdirTemp("", "kiki-space-apply-*")
		require.NoError(t, err)
		kikiHome := filepath.Join(tmp, "home")
		defer func() {
			_ = exec.Command(kikiBin, "serve", "--home", kikiHome, "--stop").Run()
			_ = os.RemoveAll(tmp)
		}()
		tgzPath := filepath.Join(tmp, "sub.tgz")
		require.NoError(t, os.WriteFile(tgzPath, rendered.Bytes, 0o600))

		cmd := exec.Command(kikiBin, "space", "apply", "--home", kikiHome, "--yes", "--no-backup", tgzPath, "--json")
		out, runErr := cmd.CombinedOutput()
		require.NoError(t, runErr, "kiki space apply failed: %s", string(out))

		guiCredsRaw, err := os.ReadFile(filepath.Join(kikiHome, "secrets", "nb-search", "gui-credentials.json"))
		require.NoError(t, err, "kiki space apply must populate secrets/nb-search/gui-credentials.json")
		var guiDoc struct {
			SchemaVersion string `json:"schema_version"`
			Slots         map[string]struct {
				ProviderID string `json:"provider_id"`
				Env        string `json:"env"`
				Binding    string `json:"binding"`
				Value      string `json:"value"`
			} `json:"slots"`
		}
		require.NoError(t, json.Unmarshal(guiCredsRaw, &guiDoc))
		require.Equal(t, "1", guiDoc.SchemaVersion)
		require.Equal(t, key.Key, guiDoc.Slots["exa.axon"].Value)
		require.Equal(t, key.Key, guiDoc.Slots["tavily.axon"].Value)
		require.NotEmpty(t, guiDoc.Slots["exa.axon"].Binding)
		require.NotEmpty(t, guiDoc.Slots["tavily.axon"].Binding)
	}
}

func TestRenderSubscriptionPack_BaseArchiveEnforcesOriginAndStripsLegacyProviders(t *testing.T) {
	allowed := []string{"gemini-4-neon", "gpt-6.2-sol"}
	key := &ent.APIKey{
		ID:            99,
		Key:           "ah-base-pack-origin-contract-key",
		PortalManaged: true,
	}
	key.Edges.Project = &ent.Project{
		ID: 12,
		Profiles: &objects.ProjectProfiles{
			ActiveProfile: "default",
			Profiles:      []objects.ProjectProfile{{Name: "default", ModelIDs: &allowed}},
		},
	}

	legacyConfig := `default_provider = "axon-message"
default_model = "gemini-4-neon"

[error_telemetry]
enabled = true
endpoint = "https://stale.example.test/old-telemetry"
connection = "axon-message"

[providers.axon-message]
type = "anthropic"
base_url = "https://stale.example.test/v1"

[providers.axon-chat]
type = "openai"
base_url = "https://stale.example.test/v1"

[providers.jev]
type = "openai"
base_url = "https://stale.example.test/v1"

[permission.reviewer.source]
kind = "connection"
connection = "jev"
protocol = "system_one"

[models.gemini-4-neon]
provider = "axon-message"
model = "gemini-4-neon"

[models."gpt-6.2-sol"]
provider = "axon-chat"
model = "gpt-6.2-sol"

[nb_search.credential_slots."exa.axon"]
provider_id = "exa"
env = "NB_SEARCH_EXA_AXON_API_KEY"

[nb_search.credential_slots."tavily.axon"]
provider_id = "tavily"
env = "NB_SEARCH_TAVILY_AXON_API_KEY"

[nb_search.credential_slots."ext.thirdparty"]
provider_id = "exa"
env = "NB_SEARCH_EXT_API_KEY"

[nb_search.provider_instances."exa.axon"]
provider_id = "exa"
enabled = true
base_url = "https://stale.example.test/raw/999"
credential_slot_id = "exa.axon"

[nb_search.provider_instances."tavily.axon"]
provider_id = "tavily"
enabled = true
base_url = "https://stale.example.test/raw/888"
credential_slot_id = "tavily.axon"

[nb_search.provider_instances."ext.thirdparty"]
provider_id = "exa"
enabled = true
base_url = "https://api.exa.ai"
credential_slot_id = "ext.thirdparty"
`
	basePath := filepath.Join(t.TempDir(), "legacy-base.tgz")
	rawBase, err := packDeterministicTGZ(map[string][]byte{
		"config/config.toml": []byte(legacyConfig),
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(basePath, rawBase, 0o600))

	customOrigin := "https://custom-data.example.edu.cn"
	svc := &PortalService{
		portalLab: PortalLabConfig{
			PublicOrigin: "https://kiki.example.edu.cn",
			DataOrigin:   customOrigin,
			BasePackPath: basePath,
		},
		basePack: &basePackCache{},
	}

	rendered, err := svc.RenderSubscriptionPack(&ResolvedPortalSubscription{APIKey: key})
	require.NoError(t, err)

	gz, err := gzip.NewReader(bytes.NewReader(rendered.Bytes))
	require.NoError(t, err)
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		b, err := io.ReadAll(tr)
		require.NoError(t, err)
		files[hdr.Name] = string(b)
	}

	var doc map[string]any
	require.NoError(t, toml.Unmarshal([]byte(files["config/config.toml"]), &doc))
	require.Equal(t, "axon", doc["default_provider"])

	providers := doc["providers"].(map[string]any)
	require.NotContains(t, providers, "axon-message")
	require.NotContains(t, providers, "axon-chat")
	require.NotContains(t, providers, "jev")
	axon := providers["axon"].(map[string]any)
	require.Equal(t, customOrigin+"/v1", axon["base_url"])
	require.Equal(t, "axon", axon["credential_id"])

	tel := doc["error_telemetry"].(map[string]any)
	require.Equal(t, customOrigin+"/v1/kiki/telemetry", tel["endpoint"])
	require.Equal(t, "axon", tel["connection"])

	perm := doc["permission"].(map[string]any)["reviewer"].(map[string]any)["source"].(map[string]any)
	require.Equal(t, "axon", perm["connection"])

	modelsMap := doc["models"].(map[string]any)
	require.Equal(t, "axon", modelsMap["gemini-4-neon"].(map[string]any)["provider"])
	require.Equal(t, "axon", modelsMap["gpt-6.2-sol"].(map[string]any)["provider"])

	nbInst := doc["nb_search"].(map[string]any)["provider_instances"].(map[string]any)
	require.Equal(t, customOrigin+"/raw/68", nbInst["exa.axon"].(map[string]any)["base_url"])
	require.Equal(t, customOrigin+"/raw/69", nbInst["tavily.axon"].(map[string]any)["base_url"])
	require.Equal(t, "https://api.exa.ai", nbInst["ext.thirdparty"].(map[string]any)["base_url"])

	creds := files["credentials/credentials.toml"]
	require.Contains(t, creds, "[providers.axon]")
	require.Contains(t, creds, `[nb_search_gui."exa.axon"]`)
	require.Contains(t, creds, `[nb_search_gui."tavily.axon"]`)
	require.NotContains(t, creds, "ext.thirdparty")
}

func TestResolveKikiDownloadRedirect_CLIStrictAndSha256(t *testing.T) {
	svc := &PortalService{}

	// 1. Present CLI + .sha256 assets resolve to direct URLs.
	restore := SetKikiReleaseSnapshotForTest(&KikiReleaseSnapshot{
		Tag:        "kiki-v0.6.1",
		Version:    "v0.6.1",
		ReleaseURL: "https://github.com/X-T-E-R/kiki/releases/tag/kiki-v0.6.1",
		Assets: map[string]string{
			"linux-cli-x64":           "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/kiki-linux-x64",
			"linux-cli-x64.sha256":    "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/kiki-linux-x64.sha256",
			"darwin-cli-arm64":        "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/kiki-darwin-arm64",
			"darwin-cli-arm64.sha256": "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/kiki-darwin-arm64.sha256",
		},
	}, "")
	defer restore()

	u, ok := svc.ResolveKikiDownloadRedirect(t.Context(), "linux-cli-x64")
	require.True(t, ok)
	require.Equal(t, "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/kiki-linux-x64", u)

	u, ok = svc.ResolveKikiDownloadRedirect(t.Context(), "linux-cli-x64.sha256")
	require.True(t, ok)
	require.Equal(t, "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/kiki-linux-x64.sha256", u)

	u, ok = svc.ResolveKikiDownloadRedirect(t.Context(), "darwin-cli-arm64.sha256")
	require.True(t, ok)
	require.Equal(t, "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/kiki-darwin-arm64.sha256", u)

	// 2. Missing CLI or .sha256 assets MUST return ("", false) and NEVER fall back to HTML releases page.
	for _, missing := range []string{"linux-cli-arm64", "linux-cli-arm64.sha256", "darwin-cli-x64", "darwin-cli-x64.sha256", "windows-x64.sha256"} {
		u, ok = svc.ResolveKikiDownloadRedirect(t.Context(), missing)
		require.False(t, ok, "missing strict target %s must not fall back to HTML", missing)
		require.Empty(t, u)
	}

	// 3. Browser GUI installer target still falls back to ReleaseURL when missing from snapshot.
	u, ok = svc.ResolveKikiDownloadRedirect(t.Context(), "windows-x64")
	require.True(t, ok)
	require.Equal(t, "https://github.com/X-T-E-R/kiki/releases/tag/kiki-v0.6.1", u)

	// 4. Unreachable GitHub API must also refuse fallback for CLI targets.
	restoreFail := SetKikiReleaseSnapshotForTest(nil, "http://127.0.0.1:1/unreachable")
	defer restoreFail()
	u, ok = svc.ResolveKikiDownloadRedirect(t.Context(), "linux-cli-x64")
	require.False(t, ok)
	require.Empty(t, u)
	u, ok = svc.ResolveKikiDownloadRedirect(t.Context(), "linux-cli-x64.sha256")
	require.False(t, ok)
	require.Empty(t, u)
}

func TestScrubTelemetryMessage_SpacesAndGeneralPOSIXPaths(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		forbidden []string
		mustHave  string
	}{
		{
			name:      "windows path with space in username",
			in:        `open C:\Users\Alex Smith\Documents\notes.txt: access denied`,
			forbidden: []string{"Alex", "Smith", "Documents", "notes.txt"},
			mustHave:  "open <path>: access denied",
		},
		{
			name:      "windows forward-slash path with spaces",
			in:        `failed reading D:/My Files/secret.pdf with status 502/503`,
			forbidden: []string{"My Files", "secret.pdf", "D:/"},
			mustHave:  "failed reading <path> with status 502/503",
		},
		{
			name:      "bare windows home dir with spaced name",
			in:        `home dir is C:\Users\Alex Smith failed`,
			forbidden: []string{"Alex", "Smith"},
			mustHave:  "home dir is <path> failed",
		},
		{
			name:      "quoted windows path with spaces and apostrophe",
			in:        `stat "C:\Users\O'Brien Alex\My Docs\file.docx" failed`,
			forbidden: []string{"O'Brien", "Alex", "file.docx"},
			mustHave:  `stat "<path>" failed`,
		},
		{
			name:      "posix home and users paths with spaces",
			in:        `read /Users/Alex Smith/Documents/notes.txt and '/home/jane doe/work/secret.env'`,
			forbidden: []string{"Alex", "Smith", "jane", "doe", "notes.txt", "secret.env"},
			mustHave:  "read <path> and '<path>'",
		},
		{
			name:      "general posix system paths",
			in:        `paths: /mnt/c/Users/Alex Smith/a.txt /opt/axonhub/conf.yml /var/log/app.log /tmp/run/x /etc/passwd /root/.ssh/id_rsa`,
			forbidden: []string{"/mnt/", "/opt/", "/var/", "/tmp/", "/etc/", "/root/", "Alex", "Smith", "id_rsa", "passwd"},
			mustHave:  "<path>",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubTelemetryMessage(tc.in)
			for _, f := range tc.forbidden {
				require.NotContains(t, got, f, "scrubbed=%q", got)
			}
			require.Contains(t, got, tc.mustHave)
		})
	}

	// Structured identifier scrubber rejects paths while preserving model IDs.
	require.Empty(t, sanitizeTelemetryIdentifier(`C:\Users\Alex Smith\doc.pdf`, 128))
	require.Empty(t, sanitizeTelemetryIdentifier(`D:/My Files/secret.pdf`, 128))
	require.Empty(t, sanitizeTelemetryIdentifier(`/opt/axonhub/secret`, 128))
	require.Empty(t, sanitizeTelemetryIdentifier(`/mnt/data/notes.txt`, 128))
	require.Equal(t, "axon-message/gemini-4-neon", sanitizeTelemetryIdentifier("axon-message/gemini-4-neon", 128))
}

func TestPortalContent_NoUpstreamCodenameAndMacOSGUIInstruction(t *testing.T) {
	ob := DefaultPortalOnboarding()
	require.Equal(t, "课题组 AI 统一接入与使用门户", ob.HeroTitle)
	require.Contains(t, ob.HeroSubtitle, "Kiki 桌面端与 OpenAI Codex")
	require.NotContains(t, ob.SkillsHint, "CPR")
	require.NotContains(t, ob.SkillsHint, "Tripo")
	require.Contains(t, ob.SkillsHint, "GPT Image 2.6")
	require.Contains(t, ob.SkillsHint, "三维模型")

	require.Len(t, ob.QuickstartSteps, 3)
	require.Contains(t, ob.QuickstartSteps[2].Description, "普通工作会话")
	require.Contains(t, ob.QuickstartSteps[2].Description, "小助理")
	require.Len(t, ob.WechatSteps, 3)
	require.Contains(t, ob.WechatSteps[2].Description, "角色：小助理")
	require.NotContains(t, ob.WechatSteps[2].Description, "角色：Kiki")

	guides := DefaultPortalGuides()
	require.Len(t, guides, 5)

	guideBySlug := map[string]*objects.PortalDocument{}
	for _, g := range guides {
		guideBySlug[g.Slug] = g
		require.NotContains(t, strings.ToLower(g.Markdown), "swe-2-flash")
		require.NotContains(t, strings.ToLower(g.Markdown), "lightning")
		require.NotContains(t, strings.ToLower(g.Markdown), "my-little-codex")
		require.NotContains(t, strings.ToLower(g.Markdown), "astra")
		require.NotContains(t, g.Markdown, "百万字")
		require.NotContains(t, g.Markdown, "1M 超长")
		require.NotContains(t, g.Markdown, "AXONHUB_API_KEY")
		require.NotContains(t, g.Markdown, `model_provider = "axonhub"`)
	}
	require.Equal(t, []string{
		"why-kiki-and-rules",
		"kiki-quickstart",
		"codex-quickstart",
		"translation-and-api",
		"skills-and-wechat",
	}, []string{guides[0].Slug, guides[1].Slug, guides[2].Slug, guides[3].Slug, guides[4].Slug})
	require.True(t, guides[0].Pinned)
	require.True(t, guides[1].Pinned)
	require.True(t, guides[2].Pinned)
	require.False(t, guides[3].Pinned)
	require.False(t, guides[4].Pinned)

	quickstart := guideBySlug["kiki-quickstart"].Markdown
	require.NotContains(t, strings.ToLower(quickstart), "xattr")
	require.Contains(t, quickstart, "SmartScreen")
	require.Contains(t, quickstart, "先安装并打开一次桌面端 Kiki")
	require.Contains(t, quickstart, "macOS 首次启动若遇未公证提示，在「应用程序」中按住 Control 键点击 Kiki 选择「打开」确认即可")
	require.Contains(t, quickstart, "开启普通工作会话")
	require.Contains(t, quickstart, "内置『小助理』角色仅用于绑定手机微信随身联动")
	require.Contains(t, quickstart, "argon-error-recovery")
	require.Contains(t, quickstart, "officecli")
	require.Contains(t, quickstart, "1.0.152")

	wechatGuide := guideBySlug["skills-and-wechat"].Markdown
	require.Contains(t, wechatGuide, "角色：`小助理`")
	require.NotContains(t, wechatGuide, "角色：`Kiki`")
	require.NotContains(t, wechatGuide, "角色：Kiki")

	codexGuide := guideBySlug["codex-quickstart"].Markdown
	require.Contains(t, codexGuide, "Open config.toml")
	require.Contains(t, codexGuide, `model_provider = "zju_lab"`)
	require.Contains(t, codexGuide, `[model_providers.zju_lab]`)
	require.Contains(t, codexGuide, `name = "ZJU Lab Gateway"`)
	require.Contains(t, codexGuide, `model_catalog_url = "https://api.zjuam.art/v1/models"`)
	require.Contains(t, codexGuide, `approvals_reviewer = "auto_review"`)
	require.Contains(t, codexGuide, `model_context_window = 600000`)
	require.Contains(t, codexGuide, `model_auto_compact_token_limit = 400000`)
	require.Contains(t, codexGuide, `max_concurrent_threads_per_session = 15`)
	require.Contains(t, codexGuide, `experimental_bearer_token`)
	require.Contains(t, codexGuide, `supports_websockets = false`)
	require.Contains(t, codexGuide, `stream_idle_timeout_ms = 300000`)
	require.Contains(t, codexGuide, `env_key = "ZJU_LAB_API_KEY"`)
	require.Contains(t, codexGuide, `wire_api = "responses"`)
	require.Contains(t, codexGuide, `codex-auto-review`)
	require.Contains(t, codexGuide, `https://github.com/NB-Corp/gpt-with-taste`)
	require.Contains(t, codexGuide, `https://kiki.zjuam.art/api/codex/gpt-with-taste.tgz`)
	require.Contains(t, codexGuide, `approval_policy = "untrusted"`)

	whyGuide := guideBySlug["why-kiki-and-rules"].Markdown
	require.Contains(t, whyGuide, "`swe-2.1`")
	require.Contains(t, whyGuide, "`deepseek-v4.1-flash`")
	require.Contains(t, whyGuide, "AGY")
	require.Contains(t, whyGuide, "Claude Code")
	require.Contains(t, whyGuide, "DSH")

	harnessGuide := guideBySlug["translation-and-api"]
	require.Contains(t, harnessGuide.Title, "其他 Harness")
	require.Contains(t, harnessGuide.Markdown, "ANTHROPIC_BASE_URL")
	require.Contains(t, harnessGuide.Markdown, "ANTHROPIC_AUTH_TOKEN")
	require.Contains(t, harnessGuide.Markdown, "`swe-2.1`")
	require.Contains(t, harnessGuide.Markdown, "OpenCode")

	// ValidatePortalSettings must pass on defaults cleanly.
	require.NoError(t, ValidatePortalSettings(objects.PortalSettings{
		Announcements:              []*objects.PortalDocument{},
		Guides:                     guides,
		ModelSeries:                DefaultPortalModelSeries(),
		AutoIncludeUnmatchedModels: true,
		Onboarding:                 ob,
	}))

	// Portal SWE series: swe-2 is retained in rules with Published: false (internal to explore)
	// so AutoIncludeUnmatchedModels never leaks it as auto-swe-2, while swe-2.1 stays published.
	var swe2Rule, swe21Rule, kimiRule, codexReviewRule, solRule *objects.PortalModelSeriesRule
	allSeries := DefaultPortalModelSeries()
	require.Len(t, allSeries, 11)
	publishedCount := 0
	for _, r := range allSeries {
		if r.Published {
			publishedCount++
		}
		switch r.Slug {
		case "sol":
			solRule = r
		case "swe-2":
			swe2Rule = r
		case "swe-2-1":
			swe21Rule = r
		case "kimi":
			kimiRule = r
		case "codex-auto-review":
			codexReviewRule = r
		}
		require.NotEqual(t, "swe-flash", r.Slug)
		require.NotContains(t, r.Title, "SWE-2 Flash")
		require.NotContains(t, strings.ToLower(r.Title), "lightning")
		require.NotContains(t, r.Subtitle+r.Badge+r.WhenToUse+r.ExpectedQuota, "百万字")
		require.NotContains(t, r.Subtitle+r.Badge+r.WhenToUse+r.ExpectedQuota, "1M 超长")
		require.NotContains(t, r.Subtitle+r.Badge+r.WhenToUse+r.ExpectedQuota, "十几篇长综述")
		for _, pat := range r.ModelPatterns {
			require.NotContains(t, strings.ToLower(pat), "flash-swe")
			require.NotContains(t, strings.ToLower(pat), "swe-2-flash")
			require.NotContains(t, strings.ToLower(pat), "lightning")
		}
	}
	require.Equal(t, 9, publishedCount)
	require.NotNil(t, codexReviewRule)
	require.False(t, codexReviewRule.Published, "codex-auto-review is internal to Codex Guardian and must not clutter curated series")
	require.NotNil(t, swe2Rule)
	require.Equal(t, "SWE-2", swe2Rule.Title)
	require.False(t, swe2Rule.Published, "swe-2 is internal to Kiki explore and must not be published on portal")
	require.Equal(t, []string{"swe-2", "devin/swe-2"}, swe2Rule.ModelPatterns)

	require.NotNil(t, swe21Rule)
	require.Equal(t, "SWE-2.1", swe21Rule.Title)
	require.True(t, swe21Rule.Published)
	require.Equal(t, []string{"swe-2.1", "swe-2-1", "devin/swe-2.1", "devin/swe-2-1"}, swe21Rule.ModelPatterns)
	require.Contains(t, swe21Rule.ExpectedQuota, "限时提供至 2026-12-19")
	require.Contains(t, swe21Rule.WhenToUse, "限时提供至 2026-12-19")
	require.NotContains(t, swe21Rule.ExpectedQuota, "一个月")
	require.NotContains(t, swe21Rule.WhenToUse, "一个月")

	require.NotNil(t, solRule)
	require.Equal(t, "长周定额，单号每周约 4–5.5B tokens（日常高频推荐优先用 GPT-6 Luna，攻坚再用 Sol）", solRule.ExpectedQuota)

	require.NotNil(t, kimiRule)
	require.Equal(t, "国产常规对话备选", kimiRule.Subtitle)
	require.Equal(t, "备选补充", kimiRule.Badge)
	require.Equal(t, "双周期滚动窗口实时刷新", kimiRule.ExpectedQuota)

	downloads := DefaultAutoSyncedDownloads()
	require.GreaterOrEqual(t, len(downloads), 5)
	require.Equal(t, "/api/kiki/mirror/windows-x64", downloads[0].URL)
	require.Equal(t, GitForWindowsMirrorURL, downloads[1].URL)

	// Synthesized default subscription pack still emits both swe-2 (for internal explore) and swe-2.1,
	// and aligns fallback personas/kiki with build-lab-pack.mjs (name: 小助理 + hidden state.json).
	synth := synthesizeDefaultBasePack("https://api.zjuam.art")
	synthByPath := map[string]string{}
	for _, entry := range synth {
		synthByPath[entry.path] = string(entry.data)
	}
	synthCfg := synthByPath["config.toml"]
	require.Contains(t, synthCfg, `[models."swe-2"]`)
	require.Contains(t, synthCfg, `[models."swe-2.1"]`)
	require.NotContains(t, strings.ToLower(synthCfg), "swe-2-flash")
	require.NotContains(t, strings.ToLower(synthCfg), "lightning")

	personaMD := synthByPath["personas/kiki/persona.md"]
	require.Contains(t, personaMD, "\nname: 小助理\n")
	require.NotContains(t, personaMD, "\nname: Kiki\n")

	var personaState struct {
		Version  int  `json:"version"`
		Archived bool `json:"archived"`
		Hidden   bool `json:"hidden"`
	}
	require.NoError(t, json.Unmarshal([]byte(synthByPath["personas/kiki/state.json"]), &personaState))
	require.Equal(t, 1, personaState.Version)
	require.False(t, personaState.Archived)
	require.True(t, personaState.Hidden)
}

func TestValidateGitHubMirrorURL_StrictAllowlistAndBinaryCheck(t *testing.T) {
	allowedAssetURLs := []string{
		"https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.0-beta.4/Kiki_0.6.0-beta.4_x64-setup.exe",
		"https://objects.githubusercontent.com/github-production-release-asset-2e65be/12345/Kiki_0.6.0_aarch64.dmg",
		"https://release-assets.githubusercontent.com/github-production-release-asset/99999/kiki-linux-x64.sha256",
	}
	for _, raw := range allowedAssetURLs {
		u, ok := ValidateGitHubMirrorURL(raw)
		require.True(t, ok, raw)
		require.True(t, IsGitHubReleaseBinaryAssetURL(u), raw)
	}

	// HTML GitHub release pages pass host validation but MUST fail binary-asset check.
	for _, htmlURL := range []string{
		"https://github.com/X-T-E-R/kiki/releases/latest",
		"https://github.com/X-T-E-R/kiki/releases/tag/kiki-v0.6.0-beta.4",
		"https://github.com/",
	} {
		u, ok := ValidateGitHubMirrorURL(htmlURL)
		require.True(t, ok, htmlURL)
		require.False(t, IsGitHubReleaseBinaryAssetURL(u), htmlURL)
	}

	// SSRF / open-proxy attempts MUST fail host/scheme validation.
	for _, bad := range []string{
		"http://github.com/X-T-E-R/kiki/releases/download/v1/a.exe",
		"https://github.com:8443/X-T-E-R/kiki/releases/download/v1/a.exe",
		"https://user:pass@github.com/X-T-E-R/kiki/releases/download/v1/a.exe",
		"https://evilgithub.com/X-T-E-R/kiki/releases/download/v1/a.exe",
		"https://githubusercontent.com/blob",
		"https://127.0.0.1/api/secret",
		"https://169.254.169.254/latest/meta-data/",
	} {
		_, ok := ValidateGitHubMirrorURL(bad)
		require.False(t, ok, bad)
	}
}

func TestRenderSubscriptionPack_VersionRoutingAndMultiEndpointSearchBinding(t *testing.T) {
	require.Equal(t, "0.7.3", ExtractKikiClientVersion("0.7.3", "Kiki/0.7.2"))
	require.Equal(t, "0.7.3", ExtractKikiClientVersion("", "Kiki/0.7.3 (Windows)"))
	require.Equal(t, "", ExtractKikiClientVersion("", "curl/8.5.0"))

	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "lab-base-pack.tgz")
	v073Path := filepath.Join(dir, "lab-base-pack-v073.tgz")

	legacyCfg := `
[nb_search.provider_instances."tavily.axon"]
provider_id = "tavily"
enabled = true
credential_slot_id = "tavily.axon"
base_url = "https://api.zjuam.art/raw/69"

[nb_search.credential_slots."tavily.axon"]
provider_id = "tavily"
env = "NB_SEARCH_TAVILY_AXON_API_KEY"

[nb_search.defaults]
search_lane = "tavily.search"
`
	v073Cfg := `
[nb_search.provider_instances."keenable.axon"]
provider_id = "keenable"
enabled = true
credential_slot_id = "keenable.axon"
base_url = "https://api.zjuam.art/raw/84"
auth_mode = "bearer"

[nb_search.provider_instances."tinyfish.axon"]
provider_id = "tinyfish"
enabled = true
credential_slot_id = "tinyfish.axon"
search_base_url = "https://api.zjuam.art/raw/85/"
fetch_base_url = "https://api.zjuam.art/raw/86/"
auth_mode = "bearer"

[nb_search.credential_slots."keenable.axon"]
provider_id = "keenable"
env = "NB_SEARCH_KEENABLE_AXON_API_KEY"

[nb_search.credential_slots."tinyfish.axon"]
provider_id = "tinyfish"
env = "NB_SEARCH_TINYFISH_AXON_API_KEY"

[nb_search.defaults]
search_lane = "keenable.search"
search_lane_fallbacks = ["tinyfish.search", "tavily.search", "duckduckgo.search"]
`
	legacyTGZ, err := packDeterministicTGZ(map[string][]byte{"config.toml": []byte(legacyCfg)})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(legacyPath, legacyTGZ, 0o600))

	v073TGZ, err := packDeterministicTGZ(map[string][]byte{"config.toml": []byte(v073Cfg)})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(v073Path, v073TGZ, 0o600))

	svc := &PortalService{
		portalLab: PortalLabConfig{
			PublicOrigin: "https://kiki.zjuam.art",
			DataOrigin:   "https://api.example.test",
			BasePackPath: legacyPath,
		},
		basePack: &basePackCache{},
	}
	key := &ent.APIKey{ID: 77, Key: "ah-synthetic-test-key"}
	resolved := &ResolvedPortalSubscription{APIKey: key}

	oldRendered, err := svc.RenderSubscriptionPackForClient(resolved, "0.7.2")
	require.NoError(t, err)
	newRendered, err := svc.RenderSubscriptionPackForClient(resolved, "0.7.3")
	require.NoError(t, err)
	require.NotEqual(t, oldRendered.ETag, newRendered.ETag)

	oldEntries, err := parseAndValidateBaseTGZ(oldRendered.Bytes)
	require.NoError(t, err)
	oldFiles := map[string]string{}
	for _, e := range oldEntries {
		oldFiles[e.path] = string(e.data)
	}
	var oldDoc map[string]any
	require.NoError(t, toml.Unmarshal([]byte(oldFiles["config.toml"]), &oldDoc))
	oldNB := oldDoc["nb_search"].(map[string]any)
	require.Equal(t, "tavily.search", oldNB["defaults"].(map[string]any)["search_lane"])
	require.Contains(t, oldFiles["credentials/credentials.toml"], `[nb_search_gui."tavily.axon"]`)
	require.NotContains(t, oldFiles["credentials/credentials.toml"], `[nb_search_gui."keenable.axon"]`)

	newEntries, err := parseAndValidateBaseTGZ(newRendered.Bytes)
	require.NoError(t, err)
	newFiles := map[string]string{}
	for _, e := range newEntries {
		newFiles[e.path] = string(e.data)
	}
	var newDoc map[string]any
	require.NoError(t, toml.Unmarshal([]byte(newFiles["config.toml"]), &newDoc))
	newNB := newDoc["nb_search"].(map[string]any)
	require.Equal(t, "keenable.search", newNB["defaults"].(map[string]any)["search_lane"])
	newInsts := newNB["provider_instances"].(map[string]any)
	require.Equal(t, "https://api.example.test/raw/84", newInsts["keenable.axon"].(map[string]any)["base_url"])
	require.Equal(t, "https://api.example.test/raw/85/", newInsts["tinyfish.axon"].(map[string]any)["search_base_url"])
	require.Equal(t, "https://api.example.test/raw/86/", newInsts["tinyfish.axon"].(map[string]any)["fetch_base_url"])
	require.Contains(t, newFiles["credentials/credentials.toml"], `[nb_search_gui."keenable.axon"]`)
	require.Contains(t, newFiles["credentials/credentials.toml"], `[nb_search_gui."tinyfish.axon"]`)
}
