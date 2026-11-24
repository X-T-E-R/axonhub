package api

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/cluster"
)

const (
	MeshHopHeader         = "X-Axon-Mesh-Hop"
	maxMeshPeekBodyBytes  = 32 << 20 // 32 MiB cap for model inspection
	meshHopHeaderLoopFlag = "1"
)

var meshDirectTransport = &http.Transport{
	Proxy: nil, // Never route WireGuard mesh traffic through HTTP(S)_PROXY env vars.
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     false,
	MaxIdleConns:          64,
	MaxIdleConnsPerHost:   32,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

// WithMeshHopGuard strips untrusted external X-Axon-Mesh-Hop headers at ingress
// unless the direct TCP peer IP matches a configured PeerMeshURLs peer IP.
func WithMeshHopGuard(node cluster.Config) gin.HandlerFunc {
	trustedIPs := trustedMeshPeerIPs(node)
	return func(c *gin.Context) {
		if c.GetHeader(MeshHopHeader) != "" {
			if !isTrustedMeshPeerRemote(c.Request.RemoteAddr, trustedIPs) {
				c.Request.Header.Del(MeshHopHeader)
			}
		}
		c.Next()
	}
}

func trustedMeshPeerIPs(node cluster.Config) map[netip.Addr]struct{} {
	ips := make(map[netip.Addr]struct{}, len(node.PeerMeshURLs))
	for _, raw := range node.PeerMeshURLs {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" {
			continue
		}
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host == "localhost" {
			ips[netip.MustParseAddr("127.0.0.1")] = struct{}{}
			ips[netip.MustParseAddr("::1")] = struct{}{}
			continue
		}
		if addr, err := netip.ParseAddr(host); err == nil {
			ips[addr.Unmap()] = struct{}{}
		}
	}
	return ips
}

func isTrustedMeshPeerRemote(remoteAddr string, trustedIPs map[netip.Addr]struct{}) bool {
	if len(trustedIPs) == 0 {
		return false
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	_, ok := trustedIPs[addr.Unmap()]
	return ok
}

// WithClusterMeshForward intercepts inbound inference requests on nodes that
// have AXONHUB_CLUSTER_PEER_MESH_URLS_JSON configured. When X-Axon-Mesh-Hop is
// not already "1" and the authenticated API key has zero local-owned matching
// channels for the requested model, it stream-forwards the request 1 hop to
// PeerMeshURLs[remoteOwner].
func WithClusterMeshForward(node cluster.Config, models *biz.ModelService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if len(node.PeerMeshURLs) == 0 || models == nil {
			c.Next()
			return
		}
		if c.GetHeader(MeshHopHeader) == meshHopHeaderLoopFlag {
			c.Next()
			return
		}
		if !isMeshForwardableInferenceRoute(c.Request.Method, c.Request.URL.Path) {
			c.Next()
			return
		}
		apiKey, ok := contexts.GetAPIKey(c.Request.Context())
		if !ok || apiKey == nil {
			c.Next()
			return
		}

		modelID, err := peekInferenceModelID(c.Request)
		if err != nil || modelID == "" {
			c.Next()
			return
		}

		owner, peerURL, err := models.ResolveMeshPeerTarget(c.Request.Context(), apiKey, modelID, node)
		if err != nil {
			log.Warn(c.Request.Context(), "mesh peer resolution failed; falling back to local pipeline",
				log.String("model", modelID), log.Cause(err))
			c.Next()
			return
		}
		if peerURL == "" {
			c.Next()
			return
		}

		log.Debug(c.Request.Context(), "forwarding inference request 1 hop over cluster mesh",
			log.String("model", modelID),
			log.String("remote_owner", owner),
		)
		forwardMeshHTTPRequest(c, peerURL)
		c.Abort()
	}
}

func isMeshForwardableInferenceRoute(method, path string) bool {
	// Responses WebSocket (GET /v1/responses) selects its model inside
	// post-handshake response.create frames and stays on the local handler.
	if method != http.MethodPost {
		return false
	}
	switch path {
	case "/v1/chat/completions",
		"/v1/completions",
		"/v1/responses",
		"/v1/responses/compact",
		"/v1/messages",
		"/anthropic/v1/messages",
		"/v1/systemone",
		"/v1/decisions",
		"/v1/images/generations",
		"/v1/images/edits",
		"/v1/embeddings",
		"/v1/rerank",
		"/jina/v1/embeddings",
		"/jina/v1/rerank":
		return true
	default:
		return false
	}
}

func peekInferenceModelID(req *http.Request) (string, error) {
	if req == nil {
		return "", nil
	}
	if req.Method == http.MethodGet {
		return strings.TrimSpace(req.URL.Query().Get("model")), nil
	}
	if req.Body == nil {
		return "", nil
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, maxMeshPeekBodyBytes+1))
	if err != nil {
		return "", err
	}
	// Restore exact original bytes for local execution or reverse proxy forwarding.
	if len(raw) > maxMeshPeekBodyBytes {
		req.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), req.Body))
		return "", nil
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	req.ContentLength = int64(len(raw))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	}

	contentType := req.Header.Get("Content-Type")
	mediaType, params, _ := mime.ParseMediaType(contentType)
	if mediaType == "multipart/form-data" && params["boundary"] != "" {
		mr := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
		for {
			part, pErr := mr.NextPart()
			if pErr != nil {
				break
			}
			if part.FormName() == "model" {
				val, _ := io.ReadAll(io.LimitReader(part, 512))
				_ = part.Close()
				return strings.TrimSpace(string(val)), nil
			}
			_ = part.Close()
		}
		return "", nil
	}

	if len(raw) == 0 {
		return "", nil
	}
	return strings.TrimSpace(gjson.GetBytes(raw, "model").String()), nil
}

// forwardMeshHTTPRequest stream-forwards the current HTTP/SSE request
// directly to a configured mesh peer with X-Axon-Mesh-Hop: 1 and FlushInterval: -1.
// It uses ReverseProxy.Rewrite (not Director) so Connection-nominated hop-by-hop
// headers are stripped before X-Axon-Mesh-Hop is stamped.
func forwardMeshHTTPRequest(c *gin.Context, peerBaseURL string) {
	target, err := url.Parse(strings.TrimRight(strings.TrimSpace(peerBaseURL), "/"))
	if err != nil || target.Host == "" {
		JSONError(c, http.StatusBadGateway, err)
		return
	}

	proxy := &httputil.ReverseProxy{
		Transport:     meshDirectTransport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			pr.Out.Header.Set(MeshHopHeader, meshHopHeaderLoopFlag)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, proxyErr error) {
			log.Warn(r.Context(), "cluster mesh 1-hop forward failed",
				log.String("peer", target.Host),
				log.Cause(proxyErr),
			)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"mesh_peer_unreachable","message":"Remote cluster peer is unreachable."}}`))
		},
	}
	proxy.ServeHTTP(c.Writer, c.Request)
}
