package biz

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

type kikiReleaseTestTransport func(*http.Request) (*http.Response, error)

func (f kikiReleaseTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestKikiSpecialReleaseHotDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AXONHUB_KIKI_SPECIAL_RELEASES_DIR", dir)
	write := func(name, contents string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644))
	}
	public := &KikiReleaseSnapshot{
		Version: "v0.6.1", Tag: "kiki-v0.6.1", ReleaseURL: defaultKikiReleasesWebURL,
		Assets: map[string]string{
			"windows-x64": "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/Kiki_0.6.1_x64-setup.exe",
			"macos-x64":   "https://github.com/X-T-E-R/kiki/releases/download/kiki-v0.6.1/Kiki_0.6.1_x64.dmg",
		},
	}
	t.Cleanup(SetKikiReleaseSnapshotForTest(public, ""))
	requests := 0
	t.Cleanup(SetKikiMirrorTransportForTest(kikiReleaseTestTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		require.Contains(t, req.URL.Path, "/kiki-v0.6.1/")
		return &http.Response{StatusCode: http.StatusOK, ContentLength: 6, Body: io.NopCloser(strings.NewReader("public"))}, nil
	})))

	svc := &PortalService{}
	assertStream := func(key, wantBody, filename, contentType string) {
		t.Helper()
		stream, status, err := svc.OpenKikiMirrorStream(t.Context(), key)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, status)
		defer stream.Body.Close()
		got, err := io.ReadAll(stream.Body)
		require.NoError(t, err)
		require.Equal(t, wantBody, string(got))
		require.Equal(t, int64(len(wantBody)), stream.ContentLength)
		require.Equal(t, filename, stream.Filename)
		require.Equal(t, contentType, stream.ContentType)
	}
	assertPublicSnapshot := func() {
		t.Helper()
		snapshot, err := svc.LatestKikiRelease(t.Context())
		require.NoError(t, err)
		require.Same(t, public, snapshot)
		require.False(t, snapshot.SpecialEdition)
	}

	assertPublicSnapshot()
	assertStream("windows-x64", "public", "Kiki_0.6.1_x64-setup.exe", "application/octet-stream")
	_, status, err := svc.OpenKikiMirrorStream(t.Context(), "../windows-x64")
	require.ErrorIs(t, err, ErrKikiTargetNotFound)
	require.Equal(t, http.StatusNotFound, status)
	require.Equal(t, 1, requests)

	win := "Kiki_0.6.2_x64-setup.exe"
	write("manifest.json", `{"targets":{"windows-x64":{"file":".reserved"},"macos-arm64":{"file":".reserved"}}}`)
	write(win, "MZ-local")
	write(win+".sha256", "local-checksum")
	assertPublicSnapshot() // Reservation hides files even though flat names already exist.
	write("next-manifest.json", `{"version":"0.6.2","tag":"lab-062","editionLabel":"实验室构建","targets":{"windows-x64":{"file":"`+win+`","contentType":"application/vnd.microsoft.portable-executable","note":"本地说明"},"windows-x64.sha256":{"file":"`+win+`.sha256"},"macos-arm64":{"file":"../secret.dmg"}}}`)
	require.NoError(t, os.Rename(filepath.Join(dir, "next-manifest.json"), filepath.Join(dir, "manifest.json")))
	assertStream(" WINDOWS-x64 ", "MZ-local", win, "application/vnd.microsoft.portable-executable")
	assertStream("windows-x64.sha256", "local-checksum", win+".sha256", "text/plain; charset=utf-8")
	require.Equal(t, 1, requests)
	assertStream("macos-x64", "public", "Kiki_0.6.1_x64.dmg", "application/octet-stream")
	require.Equal(t, 2, requests)
	redirect, ok := svc.ResolveKikiDownloadRedirect(t.Context(), "windows-x64")
	require.True(t, ok)
	require.Equal(t, public.Assets["windows-x64"], redirect)

	local, err := svc.LatestKikiRelease(t.Context())
	require.NoError(t, err)
	require.NotSame(t, public, local)
	require.True(t, local.SpecialEdition)
	require.Equal(t, "v0.6.2", local.Version)
	require.Equal(t, "lab-062", local.Tag)
	require.Equal(t, "实验室构建", local.EditionLabel)
	require.Equal(t, map[string]string{"windows-x64": "本地说明"}, local.SpecialTargets)
	delete(local.Assets, "windows-x64")
	require.Contains(t, public.Assets, "windows-x64")

	write("manifest.json", `{"targets":{"windows-x64":{"file":"../`+win+`"}}}`)
	assertPublicSnapshot() // An explicit invalid file cannot fall through to auto-discovery.
	assertStream("windows-x64", "public", "Kiki_0.6.1_x64-setup.exe", "application/octet-stream")
	require.NoError(t, os.Remove(filepath.Join(dir, "manifest.json")))
	write("Kiki_0.6.10_x64-setup.exe", "") // Empty newer file does not supersede the ready one.
	require.NoError(t, os.Mkdir(filepath.Join(dir, "staging-0.7.0"), 0o755))
	write("staging-0.7.0/Kiki_0.7.0_aarch64.dmg", "not promoted")
	write(".Kiki_0.7.0_aarch64.dmg", "hidden")
	local, err = svc.LatestKikiRelease(t.Context())
	require.NoError(t, err)
	require.Equal(t, "v0.6.2", local.Version)
	require.Equal(t, "kiki-v0.6.2", local.Tag)
	require.Equal(t, defaultKikiSpecialEditionLabel, local.EditionLabel)
	require.Len(t, local.SpecialTargets, 1)
	require.Contains(t, local.SpecialTargets["windows-x64"], "Git Bash")
	assertStream("windows-x64", "MZ-local", win, "application/vnd.microsoft.portable-executable")
	require.NoError(t, os.Remove(filepath.Join(dir, win)))
	assertPublicSnapshot() // A checksum without its installer does not activate the edition.
}

func TestKikiLocalReleaseWhenGitHubUnavailable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AXONHUB_KIKI_SPECIAL_RELEASES_DIR", dir)
	var requests atomic.Int32
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer github.Close()
	t.Cleanup(SetKikiReleaseSnapshotForTest(nil, github.URL))
	mac := "Kiki_0.6.10_aarch64.dmg"
	require.NoError(t, os.WriteFile(filepath.Join(dir, mac), []byte("DMG"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Kiki_0.6.9_aarch64.dmg"), []byte("OLDER"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"targets":{"macos-arm64":{"note":"Apple Silicon"}}}`), 0o644))

	svc := &PortalService{}
	stream, status, err := svc.OpenKikiMirrorStream(t.Context(), "macos-arm64")
	require.NoError(t, err)
	defer stream.Body.Close()
	require.Equal(t, 200, status)
	require.Equal(t, mac, stream.Filename)
	require.Zero(t, requests.Load())
	snapshot, err := svc.LatestKikiRelease(t.Context())
	require.NoError(t, err)
	require.Equal(t, "v0.6.10", snapshot.Version)
	require.Equal(t, map[string]string{"macos-arm64": "Apple Silicon"}, snapshot.SpecialTargets)
	require.EqualValues(t, 1, requests.Load())
	if err := os.Symlink(filepath.Join(dir, mac), filepath.Join(dir, "Kiki_0.6.11_aarch64.dmg")); err == nil {
		snapshot, err = svc.LatestKikiRelease(t.Context())
		require.NoError(t, err)
		require.Equal(t, "v0.6.10", snapshot.Version)
	}
}

func TestKikiUpdaterStreamAndHeadMirror(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AXONHUB_KIKI_SPECIAL_RELEASES_DIR", dir)

	require.NoError(t, os.MkdirAll(filepath.Join(dir, "updater", "stable"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "updater", "electron", "stable"), 0o755))
	latestJSON := `{"version":"0.6.2","platforms":{"windows-x86_64":{"url":"https://kiki.zjuam.art/api/kiki/mirror/windows-x64","signature":"minisig"}}}`
	latestYML := "version: 0.7.0\npath: Kiki_0.7.0_x64-setup.exe\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "updater", "stable", "latest.json"), []byte(latestJSON), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "updater", "electron", "stable", "latest.yml"), []byte(latestYML), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "updater", "stable", ".hidden.json"), []byte("{}"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "updater", "stable", "empty.json"), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Kiki_0.6.2_x64-setup.exe"), []byte("MZ-special-062-payload"), 0o644))

	svc := &PortalService{}

	// Valid Tauri JSON & Electron YAML updater assets
	s1, code1, err := svc.OpenKikiUpdaterStream("/stable/latest.json")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code1)
	require.Equal(t, "application/json; charset=utf-8", s1.ContentType)
	require.Equal(t, int64(len(latestJSON)), s1.ContentLength)
	b1, err := io.ReadAll(s1.Body)
	require.NoError(t, err)
	_ = s1.Body.Close()
	require.Equal(t, latestJSON, string(b1))

	s2, code2, err := svc.OpenKikiUpdaterStream("/electron/stable/latest.yml")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, code2)
	require.Equal(t, "application/yaml; charset=utf-8", s2.ContentType)
	require.Equal(t, int64(len(latestYML)), s2.ContentLength)
	_ = s2.Body.Close()

	// Traversal, hidden files, directories, empty files, and symlinks must all return 404
	for _, bad := range []string{
		"",
		"/",
		"/../manifest.json",
		"/../Kiki_0.6.2_x64-setup.exe",
		"/stable/../../Kiki_0.6.2_x64-setup.exe",
		`/\..\manifest.json`,
		"/stable/.hidden.json",
		"/stable/empty.json",
		"/stable",
		"/a/b/c/d/e/f/g.json",
	} {
		_, code, err := svc.OpenKikiUpdaterStream(bad)
		require.ErrorIs(t, err, ErrKikiUpdaterAssetNotFound, "input=%q", bad)
		require.Equal(t, http.StatusNotFound, code, "input=%q", bad)
	}
	if err := os.Symlink(filepath.Join(dir, "Kiki_0.6.2_x64-setup.exe"), filepath.Join(dir, "updater", "stable", "link.exe")); err == nil {
		_, code, err := svc.OpenKikiUpdaterStream("/stable/link.exe")
		require.ErrorIs(t, err, ErrKikiUpdaterAssetNotFound)
		require.Equal(t, http.StatusNotFound, code)
	}

	// HEAD on local special release preserves exact ContentLength with empty body
	headStream, headCode, err := svc.OpenKikiMirrorStreamForMethod(t.Context(), "windows-x64", http.MethodHead)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, headCode)
	require.Equal(t, int64(len("MZ-special-062-payload")), headStream.ContentLength)
	headBytes, err := io.ReadAll(headStream.Body)
	require.NoError(t, err)
	_ = headStream.Body.Close()
	require.Empty(t, headBytes)
}
