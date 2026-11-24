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
	"testing"
	"time"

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
