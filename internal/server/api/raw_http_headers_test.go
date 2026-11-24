package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestRawHTTPStripsInboundProxyAndCloudflareHeaders(t *testing.T) {
	var seenHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeaders = r.Header.Clone()
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	f := newRawHTTPFullFixture(t, upstream, []string{"exa-live-key"}, nil)

	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/raw/%d/search", f.server.URL, f.channelID), strings.NewReader(`{"query":"axon"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("CF-Connecting-IP", "203.0.113.42")
	req.Header.Set("CF-Connecting-IPv6", "2001:db8::1")
	req.Header.Set("CF-Ray", "9999999999999999-HKG")
	req.Header.Set("CF-Visitor", `{"scheme":"https"}`)
	req.Header.Set("CF-IPCountry", "US")
	req.Header.Set("CF-Worker", "axon.littleamgroup.online")
	req.Header.Set("CDN-Loop", "cloudflare")
	req.Header.Set("True-Client-IP", "203.0.113.42")
	req.Header.Set("X-Real-IP", "203.0.113.42")
	req.Header.Set("X-Forwarded-For", "203.0.113.42")
	req.Header.Set("X-Forwarded-Host", "axon-lag-origin.littleamgroup.online")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Port", "443")
	req.Header.Set("Forwarded", "for=203.0.113.42;proto=https")
	req.Header.Set("Remote-Host", "203.0.113.42")
	req.Header.Set("Via", "1.1 cloudflare")
	req.Header.Set("Cookie", "session=secret")
	req.Header.Set("X-Project-ID", "7")
	req.Header.Set("X-Channel-ID", "68")
	req.Header.Set("Ah-Request-Id", "ar-inbound")
	req.Header.Set(httpclient.ClientRequestIDHeader, "ew-client-trace")
	req.Header.Set("Authorization", "Bearer inbound-axon-key")

	resp, err := rawHTTPRetryClient(t).Do(req)
	require.NoError(t, err)
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	for _, stripped := range []string{
		"CF-Connecting-IP", "CF-Connecting-IPv6", "CF-Ray", "CF-Visitor",
		"CF-IPCountry", "CF-Worker", "CDN-Loop", "True-Client-IP",
		"X-Real-IP", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
		"X-Forwarded-Port", "Forwarded", "Remote-Host", "Via",
		"Cookie", "X-Project-ID", "X-Channel-ID", "Ah-Request-Id", "Authorization",
	} {
		require.Empty(t, seenHeaders.Values(stripped), "header %s must be stripped before upstream", stripped)
	}
	require.Equal(t, "application/json", seenHeaders.Get("Content-Type"))
	require.Equal(t, "application/json", seenHeaders.Get("Accept"))
	require.Equal(t, "ew-client-trace", seenHeaders.Get(httpclient.ClientRequestIDHeader))
	require.Equal(t, "exa-live-key", seenHeaders.Get("x-api-key"))
}

func TestRawHTTPAppliesOverrideHeadersAndProtectsFramingAndAuth(t *testing.T) {
	t.Run("legacy OverrideHeaders sets User-Agent, clears header, ignores framing, and preserves upstream auth", func(t *testing.T) {
		var seenHeaders http.Header
		var seenHost string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenHeaders = r.Header.Clone()
			seenHost = r.Host
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer upstream.Close()

		f := newRawHTTPFullFixture(t, upstream, []string{"exa-real-key"}, func(s *objects.ChannelSettings) {
			s.OverrideHeaders = []objects.HeaderEntry{
				{Key: "User-Agent", Value: "AxonHub-RawHTTP/1.0"},
				{Key: "X-Custom-Source", Value: "gateway"},
				{Key: "X-Drop-Me", Value: "__AXONHUB_CLEAR__"},
				{Key: "Host", Value: "evil.example.invalid"},
				{Key: "x-api-key", Value: "hijacked-key"},
				{Key: "Authorization", Value: "Bearer hijacked-bearer"},
			}
		})

		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/raw/%d/search", f.server.URL, f.channelID), strings.NewReader(`{"query":"ua"}`))
		require.NoError(t, err)
		req.Header.Set("User-Agent", "Python-urllib/3.11")
		req.Header.Set("X-Drop-Me", "stale-value")

		resp, err := rawHTTPRetryClient(t).Do(req)
		require.NoError(t, err)
		_, _ = io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode)

		require.Equal(t, "AxonHub-RawHTTP/1.0", seenHeaders.Get("User-Agent"))
		require.Equal(t, "gateway", seenHeaders.Get("X-Custom-Source"))
		require.Empty(t, seenHeaders.Values("X-Drop-Me"))
		require.NotEqual(t, "evil.example.invalid", seenHost)
		require.Equal(t, "exa-real-key", seenHeaders.Get("x-api-key"))
		require.Empty(t, seenHeaders.Values("Authorization"))
	})

	t.Run("HeaderOverrideOperations supports set, delete, rename, copy without leaking inbound caller auth", func(t *testing.T) {
		var seenHeaders http.Header
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenHeaders = r.Header.Clone()
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer upstream.Close()

		f := newRawHTTPFullFixture(t, upstream, []string{"exa-op-key"}, func(s *objects.ChannelSettings) {
			s.OverrideHeaders = []objects.HeaderEntry{{Key: "User-Agent", Value: "legacy-ignored"}}
			s.HeaderOverrideOperations = []objects.OverrideOperation{
				{Op: objects.OverrideOpSet, Path: "User-Agent", Value: "AxonHub-Ops/2.0"},
				{Op: objects.OverrideOpDelete, Path: "X-Remove"},
				{Op: objects.OverrideOpRename, From: "X-Old-Name", To: "X-New-Name"},
				{Op: objects.OverrideOpCopy, From: "X-Copy-Src", To: "X-Copy-Dst"},
				{Op: objects.OverrideOpCopy, From: "Authorization", To: "X-Leaked-Auth"},
				{Op: objects.OverrideOpSet, Path: "X-Conditional-Skipped", Value: "must-not-set", Condition: `model == "gpt-4"`},
				{Op: objects.OverrideOpSet, Path: "Invalid Header\r\n", Value: "bad"},
				{Op: objects.OverrideOpSet, Path: "X-Bad-Value", Value: "line1\r\nEvil: 1"},
			}
		})

		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/raw/%d/search", f.server.URL, f.channelID), strings.NewReader(`{}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer caller-secret-must-not-copy")
		req.Header.Set("X-Remove", "bye")
		req.Header.Set("X-Old-Name", "moved")
		req.Header.Set("X-Copy-Src", "copied")

		resp, err := rawHTTPRetryClient(t).Do(req)
		require.NoError(t, err)
		_, _ = io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode)

		require.Equal(t, "AxonHub-Ops/2.0", seenHeaders.Get("User-Agent"))
		require.Empty(t, seenHeaders.Values("X-Remove"))
		require.Empty(t, seenHeaders.Values("X-Old-Name"))
		require.Equal(t, "moved", seenHeaders.Get("X-New-Name"))
		require.Equal(t, "copied", seenHeaders.Get("X-Copy-Src"))
		require.Equal(t, "copied", seenHeaders.Get("X-Copy-Dst"))
		require.Empty(t, seenHeaders.Values("X-Leaked-Auth"))
		require.Empty(t, seenHeaders.Values("X-Conditional-Skipped"))
		require.Empty(t, seenHeaders.Values("X-Bad-Value"))
		require.Equal(t, "exa-op-key", seenHeaders.Get("x-api-key"))
	})
}

func TestRawHTTP432AutoDisableAndReplayPreservesCleanHeaders(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	type observedCall struct {
		auth   string
		ua     string
		cfIP   string
		method string
		path   string
	}
	var seen []observedCall

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		mu.Lock()
		seen = append(seen, observedCall{
			auth:   r.Header.Get("Authorization"),
			ua:     r.Header.Get("User-Agent"),
			cfIP:   r.Header.Get("CF-Connecting-IP"),
			method: r.Method,
			path:   r.URL.Path,
		})
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(432)
			_, _ = w.Write([]byte(`{"detail":{"error":"This request exceeds your plan's set usage limit."}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"results":[{"title":"tavily-ok"}]}`))
	}))
	defer upstream.Close()

	f := newRawHTTPFullFixture(t, upstream, []string{"tvly-exhausted", "tvly-healthy"}, func(s *objects.ChannelSettings) {
		s.RawHTTP = &objects.ChannelRawHTTP{Enabled: true, Resource: "exa-search", AuthType: "bearer"}
		s.OverrideHeaders = []objects.HeaderEntry{{Key: "User-Agent", Value: "AxonHub-Search/1.0"}}
		s.FailurePolicy = &objects.ChannelFailurePolicy{
			Mode: objects.ChannelFailurePolicyModeOverride,
			KeyProfiles: []objects.FailurePolicyProfile{{
				ID:                "tavily-disable-quota-432",
				Name:              "Disable Tavily key on 401/402/432",
				AllowReplay:       lo.ToPtr(true),
				Sources:           []objects.FailurePolicyEventSource{objects.FailurePolicyEventSourceRequestFailure},
				ConditionCombiner: objects.FailurePolicyConditionCombinerAnd,
				Conditions: objects.ChannelKeyHealthCheckPolicyCondition{
					StatusCodes:     []int{http.StatusUnauthorized, http.StatusPaymentRequired, 432},
					MinFailureCount: lo.ToPtr(1),
				},
				Actions: []objects.FailurePolicyAction{{Type: objects.FailurePolicyActionDisableKey}},
			}},
		}
	})
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), f.db))

	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/raw/%d/search", f.server.URL, f.channelID), strings.NewReader(`{"query":"tavily"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Python-urllib/3.11")
	req.Header.Set("CF-Connecting-IP", "198.51.100.7")

	resp, err := rawHTTPRetryClient(t).Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, `{"results":[{"title":"tavily-ok"}]}`, string(body))
	require.EqualValues(t, 2, calls.Load())

	mu.Lock()
	require.Len(t, seen, 2)
	first, second := seen[0], seen[1]
	mu.Unlock()
	require.NotEqual(t, first.auth, second.auth)
	require.Equal(t, "AxonHub-Search/1.0", first.ua)
	require.Equal(t, "AxonHub-Search/1.0", second.ua)
	require.Empty(t, first.cfIP)
	require.Empty(t, second.cfIP)

	saved := f.db.Channel.GetX(ctx, f.channelID)
	require.Equal(t, channel.StatusEnabled, saved.Status)
	require.Len(t, saved.DisabledAPIKeys, 1)
	require.Equal(t, 432, saved.DisabledAPIKeys[0].ErrorCode)
	require.Equal(t, strings.TrimPrefix(first.auth, "Bearer "), saved.DisabledAPIKeys[0].Key)
}

func TestRawHTTPExaTeamBlockedOnContentsRecoversAlternateKey(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"Your team is not permitted to access this endpoint.","tag":"TEAM_BLOCKED"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"results":[{"id":"https://example.com","text":"ok"}]}`))
	}))
	defer upstream.Close()

	f := newRawHTTPFullFixture(t, upstream, []string{"exa-blocked", "exa-healthy"}, func(s *objects.ChannelSettings) {
		s.FailurePolicy = &objects.ChannelFailurePolicy{
			Mode: objects.ChannelFailurePolicyModeOverride,
			KeyProfiles: []objects.FailurePolicyProfile{{
				ID:                "exa-disable-team-blocked-403",
				Name:              "Disable Exa key on 403 TEAM_BLOCKED",
				AllowReplay:       lo.ToPtr(true),
				Sources:           []objects.FailurePolicyEventSource{objects.FailurePolicyEventSourceRequestFailure},
				ConditionCombiner: objects.FailurePolicyConditionCombinerAnd,
				Conditions: objects.ChannelKeyHealthCheckPolicyCondition{
					StatusCodes:     []int{http.StatusForbidden},
					MinFailureCount: lo.ToPtr(1),
					Expr:            `status == 403 && method == "POST" && (path == "/search" || path == "/contents" || path == "/answer" || path == "/findSimilar") && errorTag == "TEAM_BLOCKED"`,
				},
				Actions: []objects.FailurePolicyAction{{Type: objects.FailurePolicyActionDisableKey}},
			}},
		}
	})
	ctx := authz.WithTestBypass(ent.NewContext(t.Context(), f.db))

	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/raw/%d/contents", f.server.URL, f.channelID), strings.NewReader(`{"urls":["https://example.com"]}`))
	require.NoError(t, err)
	resp, err := rawHTTPRetryClient(t).Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, string(body), `"text":"ok"`)
	require.EqualValues(t, 2, calls.Load())

	saved := f.db.Channel.GetX(ctx, f.channelID)
	require.Equal(t, channel.StatusEnabled, saved.Status)
	require.Len(t, saved.DisabledAPIKeys, 1)
	require.Equal(t, http.StatusForbidden, saved.DisabledAPIKeys[0].ErrorCode)
}
