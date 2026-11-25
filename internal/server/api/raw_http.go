package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
	"golang.org/x/net/http/httpguts"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xjson"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/cluster"
	"github.com/looplj/axonhub/internal/server/middleware"
	"github.com/looplj/axonhub/llm/httpclient"
)

type RawHTTPHandlersParams struct {
	fx.In
	ChannelService    *biz.ChannelService
	Ent               *ent.Client
	SystemService     *biz.SystemService               `optional:"true"`
	Node              cluster.Config                   `optional:"true"`
	ObservationWriter *biz.ForwardingObservationWriter `optional:"true"`
}
type RawHTTPHandlers struct {
	channels    *biz.ChannelService
	db          *ent.Client
	system      *biz.SystemService
	node        cluster.Config
	observation *biz.ForwardingObservationWriter
}

func NewRawHTTPHandlers(p RawHTTPHandlersParams) *RawHTTPHandlers {
	return &RawHTTPHandlers{channels: p.ChannelService, db: p.Ent, system: p.SystemService, node: p.Node, observation: p.ObservationWriter}
}

func (h *RawHTTPHandlers) Proxy(c *gin.Context) {
	ctx := contexts.EnsureContainer(c.Request.Context())
	c.Request = c.Request.WithContext(ctx)
	key, ok := contexts.GetAPIKey(ctx)
	if !ok || !authz.HasScope(ctx, scopes.ScopeWriteRequests) {
		JSONError(c, http.StatusForbidden, errors.New("request access required"))
		return
	}
	id, err := strconv.Atoi(c.Param("channelID"))
	if err != nil || id <= 0 {
		JSONError(c, 404, errors.New("raw HTTP channel unavailable"))
		return
	}
	// The only bypass is retrieval of a fixed channel; channel kind and both
	// authorization upper bounds are checked before status, address, or
	// credentials are inspected so unauthorized callers cannot probe whether a
	// forbidden channel is enabled or disabled.
	row, err := h.channels.ResolveRawHTTPChannel(authz.WithSystemBypass(ctx, "raw-http-channel-lookup"), id)
	if err != nil {
		if ent.IsNotFound(err) {
			JSONError(c, http.StatusForbidden, errors.New("raw HTTP channel unavailable"))
			return
		}
		JSONError(c, http.StatusServiceUnavailable, errors.New("raw HTTP channel unavailable"))
		return
	}
	if !biz.IsRawHTTPChannel(row) || !biz.KeyAllowsChannel(key, id, row.Tags) {
		JSONError(c, http.StatusForbidden, errors.New("raw HTTP channel unavailable"))
		return
	}
	raw := row.Settings.RawHTTP
	if !biz.KeyAllowsModel(key, raw.Resource) {
		JSONError(c, http.StatusForbidden, errors.New("raw HTTP resource is not allowed"))
		return
	}
	suffix := strings.TrimPrefix(c.Request.URL.EscapedPath(), "/raw/"+c.Param("channelID"))
	decoded, err := url.PathUnescape(suffix)
	if err != nil || !strings.HasPrefix(suffix, "/") || !biz.RawHTTPPathAllowed(decoded) {
		JSONError(c, http.StatusBadRequest, errors.New("invalid raw HTTP path"))
		return
	}
	if row.Status != channel.StatusEnabled {
		JSONError(c, http.StatusServiceUnavailable, errors.New("raw HTTP channel unavailable"))
		return
	}
	ch, err := h.channels.OpenRawHTTPChannel(ctx, row)
	if err != nil {
		var ownerErr *biz.ExecutionOwnerError
		if errors.As(err, &ownerErr) {
			if c.GetHeader(MeshHopHeader) != meshHopHeaderLoopFlag && ownerErr.Owner != "" && ownerErr.Owner != h.node.NodeID {
				if peerURL := h.node.PeerMeshURL(ownerErr.Owner); peerURL != "" {
					forwardMeshHTTPRequest(c, peerURL, h.node, h.system)
					return
				}
			}
			c.Header("Cache-Control", "no-store")
			c.JSON(http.StatusConflict, gin.H{"error": gin.H{"code": "execution_owner_mismatch", "message": "Raw HTTP channel does not execute on this node."}, "execution": "not_executed"})
			return
		}
		JSONError(c, http.StatusServiceUnavailable, errors.New("raw HTTP channel unavailable"))
		return
	}
	base, _ := url.Parse(ch.BaseURL) // validated when the current channel is loaded
	escapedPrefix := strings.TrimRight(base.EscapedPath(), "/")
	base.Path = strings.TrimRight(base.Path, "/") + decoded
	base.RawPath = escapedPrefix + suffix
	base.RawQuery = c.Request.URL.RawQuery
	base.ForceQuery = c.Request.URL.ForceQuery

	started := time.Now()
	status := request.StatusFailed
	stream := false
	var initialAttempt *biz.RawHTTPCredentialAttempt
	var retryTransport *rawHTTPRetryTransport
	defer func() {
		canceled := ctx.Err() != nil
		if retryTransport != nil {
			retryTransport.FinishActiveAttempt()
		}
		initialAttempt.Finish(0, biz.CredentialAttemptCanceled)
		if canceled && (retryTransport == nil || retryTransport.ObservedFailureStatus() == 0) {
			status = request.StatusCanceled
		}
		h.observe(context.WithoutCancel(ctx), key, id, raw.Resource, middleware.EffectiveClientIP(c), status, stream, time.Since(started), httpclient.CorrelationHeaders(c.Request.Header))
	}()

	initialAttempt = h.channels.ReserveRawHTTPCredential(ctx, ch, nil, true)
	if initialAttempt == nil || initialAttempt.Key == "" {
		JSONError(c, http.StatusServiceUnavailable, errors.New("raw HTTP channel has no eligible credentials"))
		return
	}

	maxAttempts := min(ch.RoutableCredentialCount(), rawHTTPMaxAttempts)
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	retryTransport = &rawHTTPRetryTransport{
		channels:       h.channels,
		channel:        ch,
		defaultClient:  ch.HTTPClient,
		authType:       raw.AuthType,
		authHeader:     raw.AuthHeader,
		rawPath:        decoded,
		initialKey:     initialAttempt.Key,
		initialAttempt: initialAttempt,
		maxAttempts:    maxAttempts,
		disableRetries: ch.Settings != nil && ch.Settings.DisableRetries,
	}
	defer retryTransport.CloseIdleConnections()

	proxy := &httputil.ReverseProxy{
		Transport:     retryTransport,
		FlushInterval: -1,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = base
			p.Out.Host = base.Host
			p.Out.GetBody = nil
			p.Out.Trailer = nil
			for _, name := range middleware.DefaultAPIKeyConfig.Headers {
				p.Out.Header.Del(name)
			}
			if raw.AuthHeader != "" {
				p.Out.Header.Del(raw.AuthHeader)
			}
			stripRawHTTPInboundHeaders(p.Out.Header)
			applyRawHTTPOverrideHeaders(p.Out.Header, ch.GetHeaderOverrideOperations())
			p.Out.Header.Del("Ah-Request-Id")
			p.Out.Header.Set(httpclient.ClientRequestIDHeader, c.Request.Header.Get(httpclient.ClientRequestIDHeader))
			// Re-strip spoofed subject headers after channel overrides so only
			// server-authenticated identity is forwarded when enabled.
			stripRawHTTPSubjectHeaders(p.Out.Header)
			if raw.ShouldForwardSubject() && key != nil {
				keyIDStr := strconv.Itoa(key.ID)
				projIDStr := strconv.Itoa(key.ProjectID)
				p.Out.Header.Set("X-Axon-Subject-Key-ID", keyIDStr)
				p.Out.Header.Set("X-Axon-Subject-Project-ID", projIDStr)
				if signingKey := deriveMeshSigningKey(ctx, h.node, h.system); len(signingKey) > 0 {
					p.Out.Header.Set("X-Axon-Subject-Sig", signRawHTTPSubject(signingKey, keyIDStr, projIDStr, time.Now().UTC()))
				}
			}
			// Always write upstream auth headers last so channel header overrides
			// cannot overwrite or strip credential injection.
			setRawHTTPAuth(p.Out.Header, raw.AuthType, raw.AuthHeader, initialAttempt.Key)
		},
		ModifyResponse: func(r *http.Response) error {
			stream = strings.HasPrefix(r.Header.Get("Content-Type"), "text/event-stream")
			// Credentials are never returned even if an upstream reflects them as headers.
			for _, name := range middleware.DefaultAPIKeyConfig.Headers {
				r.Header.Del(name)
			}
			r.Header.Del(raw.AuthHeader)
			// Upstream reflections must not override the ingress correlation IDs.
			r.Header.Del(httpclient.ClientRequestIDHeader)
			r.Header.Del("Ah-Request-Id")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "upstream connection failed", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(&rawHTTPInformationalWriter{ResponseWriter: c.Writer}, c.Request)
	if c.Writer.Status() < 400 {
		status = request.StatusCompleted
	}
}

// rawHTTPInformationalWriter forwards 1xx informational headers directly to the
// unwrapped http.ResponseWriter because Gin's ResponseWriter defers WriteHeader
// until body write and would otherwise overwrite 103 with the final status.
type rawHTTPInformationalWriter struct {
	gin.ResponseWriter
}

func (w *rawHTTPInformationalWriter) WriteHeader(code int) {
	if code >= 100 && code <= 199 {
		if unwrapped, ok := w.ResponseWriter.(interface{ Unwrap() http.ResponseWriter }); ok && unwrapped.Unwrap() != nil {
			unwrapped.Unwrap().WriteHeader(code)
			return
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

// Use the existing request inventory, storing only metadata. Unknown usage has
// no UsageLog row, so it remains absent rather than fabricated zero tokens.
func (h *RawHTTPHandlers) observe(ctx context.Context, key *ent.APIKey, channelID int, resource, ip string, status request.Status, stream bool, latency time.Duration, headers http.Header) {
	now := time.Now()
	omitted := objects.Disposition{Intent: "omit", Location: "none", Outcome: "omitted", CapturedAt: now}
	requestHeaders, _ := xjson.Marshal(headers)
	persist := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		ctx = authz.WithSystemBypass(ctx, "raw-http-request-observation")
		_, err := h.db.Request.Create().SetCreatedAt(now).SetProjectID(key.ProjectID).SetAPIKeyID(key.ID).SetChannelID(channelID).
			SetModelID(resource).SetFormat("http/raw").SetSource(request.SourceAPI).SetStatus(status).SetStream(stream).SetClientIP(ip).
			SetMetricsLatencyMs(latency.Milliseconds()).SetRequestHeaders(requestHeaders).SetRequestBody(objects.JSONRawMessage("null")).
			SetEvidenceDisposition(&objects.EvidenceDisposition{Version: 1, RequestBody: omitted, ResponseBody: omitted, ResponseChunks: omitted}).Save(ctx)
		return err
	}
	var err error
	if h.observation != nil {
		err = h.observation.SubmitRawHTTPMetadata(ctx, int64(len(requestHeaders))+4096, persist)
	} else {
		err = persist(ctx)
	}
	if err != nil {
		log.Warn(ctx, "raw HTTP request metadata could not be stored")
	}
}

// stripRawHTTPInboundHeaders removes hop-by-hop, Axon internal, mesh, subject,
// and inbound reverse-proxy / CDN headers (such as Cloudflare CF-* and
// X-Forwarded-*) so upstream SaaS APIs behind Cloudflare or another CDN never
// reject proxied requests with Error 1000 or loop-detection errors.
func stripRawHTTPInboundHeaders(header http.Header) {
	if header == nil {
		return
	}
	for name := range header {
		if shouldStripRawHTTPInboundHeader(name) {
			delete(header, name)
		}
	}
}

func shouldStripRawHTTPInboundHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(lower, "cf-") ||
		strings.HasPrefix(lower, "x-forwarded-") ||
		strings.HasPrefix(lower, "x-axon-subject") {
		return true
	}
	switch lower {
	case "connection", "upgrade", "te", "trailer", "keep-alive",
		"proxy-connection", "proxy-authenticate", "proxy-authorization",
		"cookie", "x-project-id", "x-channel-id", "ah-request-id",
		"cdn-loop", "true-client-ip", "x-real-ip", "forwarded",
		"remote-host", "x-original-forwarded-for", "x-client-ip",
		"x-cluster-client-ip", "fastly-client-ip", "fly-client-ip", "via",
		strings.ToLower(MeshHopHeader),
		strings.ToLower(MeshClientIPHeader),
		strings.ToLower(MeshClientIPSigHeader):
		return true
	default:
		return false
	}
}

func stripRawHTTPSubjectHeaders(headers http.Header) {
	for name := range headers {
		if strings.HasPrefix(strings.ToLower(name), "x-axon-subject") {
			headers.Del(name)
		}
	}
}

// applyRawHTTPOverrideHeaders applies channel-configured header override
// operations (from HeaderOverrideOperations or legacy OverrideHeaders) to an
// outbound Raw HTTP request before correlation and upstream authentication
// headers are attached.
func applyRawHTTPOverrideHeaders(header http.Header, ops []objects.OverrideOperation) {
	if header == nil || len(ops) == 0 {
		return
	}
	for _, op := range ops {
		// Raw HTTP channels have no LLM RenderContext; skip conditional LLM ops
		// rather than applying them unconditionally.
		if strings.TrimSpace(op.Condition) != "" {
			continue
		}
		switch op.Op {
		case objects.OverrideOpSet:
			target := strings.TrimSpace(op.Path)
			if target == "" || !httpguts.ValidHeaderFieldName(target) || isBlockedRawHTTPOverrideHeader(target) {
				continue
			}
			if op.Value == biz.ClearHeaderDirective {
				header.Del(target)
				continue
			}
			if !httpguts.ValidHeaderFieldValue(op.Value) {
				continue
			}
			header.Set(target, op.Value)
		case objects.OverrideOpDelete:
			target := strings.TrimSpace(op.Path)
			if target == "" || !httpguts.ValidHeaderFieldName(target) || isBlockedRawHTTPOverrideHeader(target) {
				continue
			}
			header.Del(target)
		case objects.OverrideOpRename:
			from := strings.TrimSpace(op.From)
			to := strings.TrimSpace(op.To)
			if from == "" || to == "" || !httpguts.ValidHeaderFieldName(from) || !httpguts.ValidHeaderFieldName(to) || isBlockedRawHTTPOverrideHeader(from) || isBlockedRawHTTPOverrideHeader(to) {
				continue
			}
			values := header.Values(from)
			if len(values) == 0 {
				continue
			}
			header.Del(from)
			for _, v := range values {
				header.Add(to, v)
			}
		case objects.OverrideOpCopy:
			from := strings.TrimSpace(op.From)
			to := strings.TrimSpace(op.To)
			if from == "" || to == "" || !httpguts.ValidHeaderFieldName(from) || !httpguts.ValidHeaderFieldName(to) || isBlockedRawHTTPOverrideHeader(from) || isBlockedRawHTTPOverrideHeader(to) {
				continue
			}
			for _, v := range header.Values(from) {
				header.Add(to, v)
			}
		}
	}
}

func isBlockedRawHTTPOverrideHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "host", "content-length", "transfer-encoding",
		"connection", "upgrade", "te", "trailer", "keep-alive",
		"proxy-connection", "proxy-authenticate", "proxy-authorization":
		return true
	default:
		return false
	}
}

func signRawHTTPSubject(signingKey []byte, keyID, projectID string, now time.Time) string {
	return signMeshClientIP(signingKey, keyID+":"+projectID, now)
}
