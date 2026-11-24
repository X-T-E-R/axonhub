package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/biz"
)

type ipBlocklistPolicyKey struct{}
type trustedMeshClientIPKey struct{}

// WithTrustedMeshClientIP records a verified original client IP authenticated
// over a trusted cluster mesh hop (peer TCP IP + cluster shared-secret HMAC).
// Untrusted external requests must never populate this context value.
func WithTrustedMeshClientIP(ctx context.Context, addr netip.Addr) context.Context {
	if !addr.IsValid() {
		return ctx
	}
	return context.WithValue(ctx, trustedMeshClientIPKey{}, addr.Unmap())
}

// TrustedMeshClientIP returns the verified original client IP propagated across
// a trusted cluster mesh hop, if present.
func TrustedMeshClientIP(ctx context.Context) (netip.Addr, bool) {
	if ctx == nil {
		return netip.Addr{}, false
	}
	addr, ok := ctx.Value(trustedMeshClientIPKey{}).(netip.Addr)
	if !ok || !addr.IsValid() {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// EffectiveClientIP returns the verified mesh-forwarded original client IP when
// present, falling back to Gin's ClientIP.
func EffectiveClientIP(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if trusted, ok := TrustedMeshClientIP(c.Request.Context()); ok {
		return trusted.String()
	}
	return c.ClientIP()
}

// WithIPBlocklist blocks external API requests from configured IP addresses or CIDR ranges.
func WithIPBlocklist(systemService *biz.SystemService) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Bind the service, not a settings snapshot: upgraded transports must apply
		// the current policy again before each generation.
		ctx := context.WithValue(c.Request.Context(), ipBlocklistPolicyKey{}, systemService)
		c.Request = c.Request.WithContext(ctx)
		if err := CheckIPBlocklist(c); err != nil {
			AbortWithError(c, http.StatusForbidden, err)
			return
		}
		c.Next()
	}
}

// CheckIPBlocklist evaluates the current policy installed by WithIPBlocklist
// without writing to the response. It preserves that middleware's client-IP
// candidates; per-key allowlists independently check only the direct TCP peer.
func CheckIPBlocklist(c *gin.Context) error {
	systemService, installed := c.Request.Context().Value(ipBlocklistPolicyKey{}).(*biz.SystemService)
	if !installed {
		return nil
	}
	clientIPs := clientIPCandidates(c)
	if len(clientIPs) == 0 {
		return nil
	}
	ctx := authz.WithSystemBypass(c.Request.Context(), "ip-blocklist-middleware")
	settings := systemService.SecuritySettingsOrDefault(ctx)
	if isBlockedIP(clientIPs, settings.BlockedIPs) {
		return errors.New("IP address is blocked")
	}
	return nil
}

func clientIPCandidates(c *gin.Context) []string {
	candidates := make([]string, 0, 3)
	seen := make(map[string]struct{}, 3)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}

		if _, ok := seen[value]; ok {
			return
		}

		seen[value] = struct{}{}
		candidates = append(candidates, value)
	}

	if trusted, ok := TrustedMeshClientIP(c.Request.Context()); ok {
		add(trusted.String())
	} else {
		add(c.ClientIP())
	}

	if xff := c.Request.Header.Get("X-Forwarded-For"); xff != "" {
		before, _, _ := strings.Cut(xff, ",")
		add(before)
	}

	add(c.Request.Header.Get("X-Real-IP"))

	return candidates
}

func isBlockedIP(clientIPs []string, blockedIPs []string) bool {
	for _, clientIP := range clientIPs {
		clientAddr, err := netip.ParseAddr(clientIP)
		if err != nil {
			log.Warn(context.Background(), "failed to parse client IP", log.String("client_ip", clientIP), log.Cause(err))
			continue
		}

		if isBlockedAddr(clientAddr, blockedIPs) {
			return true
		}
	}

	return false
}

func isBlockedAddr(clientAddr netip.Addr, blockedIPs []string) bool {
	for _, item := range blockedIPs {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}

		if strings.Contains(item, "/") {
			prefix, err := netip.ParsePrefix(item)
			if err != nil {
				log.Warn(context.Background(), "failed to parse blocked IP prefix", log.String("blocked_ip", item), log.Cause(err))
				continue
			}

			if prefix.Contains(clientAddr) {
				return true
			}

			continue
		}

		blockedAddr, err := netip.ParseAddr(item)
		if err != nil {
			log.Warn(context.Background(), "failed to parse blocked IP", log.String("blocked_ip", item), log.Cause(err))
			continue
		}

		if blockedAddr == clientAddr {
			return true
		}
	}

	return false
}

// isAllowedRemoteIP reports whether the direct TCP peer (Gin Context.RemoteIP)
// matches any entry in the per-key allowlist. Only the peer address is checked:
// forwarding headers (X-Forwarded-For / X-Real-IP) are ignored for per-key
// allowlists because they can be spoofed by the client. An empty allowlist is
// never expected here (callers gate on len > 0); an unparseable peer denies.
// IsAllowedAPIKeyIP evaluates the API key's AllowedIps policy against the direct
// remote peer IP using the same matcher enforced by standard API key middleware.
func IsAllowedAPIKeyIP(c *gin.Context, allowedIPs []string) bool {
	if len(allowedIPs) == 0 {
		return true
	}
	return isAllowedRemoteIP(c, allowedIPs)
}

func isAllowedRemoteIP(c *gin.Context, allowedIPs []string) bool {
	if trusted, ok := TrustedMeshClientIP(c.Request.Context()); ok {
		return isBlockedAddr(trusted, allowedIPs)
	}

	peer := c.RemoteIP()
	if peer == "" {
		return false
	}

	peerAddr, err := netip.ParseAddr(peer)
	if err != nil {
		log.Warn(context.Background(), "failed to parse remote client IP", log.String("client_ip", peer), log.Cause(err))
		return false
	}

	return isBlockedAddr(peerAddr, allowedIPs)
}
