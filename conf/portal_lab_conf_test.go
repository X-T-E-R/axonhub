package conf

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadPortalLabAndClusterMeshEnvVars(t *testing.T) {
	t.Setenv("AXONHUB_SUBSCRIPTION_HMAC_SECRET", "env-pinned-hmac-secret")
	t.Setenv("AXONHUB_PORTAL_PUBLIC_ORIGIN", "https://kiki.zjuam.art")
	t.Setenv("AXONHUB_PORTAL_DATA_ORIGIN", "https://api.zjuam.art")
	t.Setenv("AXONHUB_LAB_BASE_PACK_PATH", "/opt/axonhub/lab-kiki-pack/lab-base-pack.tgz")
	t.Setenv("AXONHUB_LAB_SKILLS_DIR", "/opt/axonhub/lab-kiki-pack/skills")
	t.Setenv("AXONHUB_CLUSTER_PEER_MESH_URLS_JSON", `{"lag":"http://10.77.48.1:18091","gcp-nailong-usw1":"http://10.77.48.3:18091","gcp-kiki-usw1":"http://10.77.48.4:18091"}`)

	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, "env-pinned-hmac-secret", cfg.APIServer.SubscriptionSecret)
	require.Equal(t, "https://kiki.zjuam.art", cfg.APIServer.PortalLab.PublicOrigin)
	require.Equal(t, "https://api.zjuam.art", cfg.APIServer.PortalLab.DataOrigin)
	require.Equal(t, "/opt/axonhub/lab-kiki-pack/lab-base-pack.tgz", cfg.APIServer.PortalLab.BasePackPath)
	require.Equal(t, "/opt/axonhub/lab-kiki-pack/skills", cfg.APIServer.PortalLab.SkillsDir)
	require.Equal(t, "http://10.77.48.1:18091", cfg.Cluster.PeerMeshURL("lag"))
	require.Equal(t, "http://10.77.48.3:18091", cfg.Cluster.PeerMeshURL("gcp-nailong-usw1"))
	require.Equal(t, "http://10.77.48.4:18091", cfg.Cluster.PeerMeshURL("gcp-kiki-usw1"))

	// Non-IP DNS hostnames must be rejected by cluster PeerMeshURLs validation.
	t.Setenv("AXONHUB_CLUSTER_PEER_MESH_URLS_JSON", `{"peer":"https://evil.example.com"}`)
	_, err = Load()
	require.Error(t, err)
}
