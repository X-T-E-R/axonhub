package middleware

import (
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	defaultMaxTrackedIPs = 16384
	defaultStaleBucket   = 15 * time.Minute
)

type tokenBucket struct {
	tokens   float64
	lastSeen time.Time
}

// IPRateLimiter is a bounded in-memory per-key token-bucket limiter safe for
// concurrent HTTP requests.
type IPRateLimiter struct {
	mu       sync.Mutex
	rate     float64 // tokens per second
	burst    float64
	maxKeys  int
	staleTTL time.Duration
	now      func() time.Time
	buckets  map[string]*tokenBucket
}

// NewIPRateLimiter constructs a token-bucket limiter refilling at ratePerSec
// up to burst tokens per distinct key (typically client IP or API key ID).
func NewIPRateLimiter(ratePerSec float64, burst int) *IPRateLimiter {
	if ratePerSec <= 0 {
		ratePerSec = 1
	}
	if burst < 1 {
		burst = 1
	}
	return &IPRateLimiter{
		rate:     ratePerSec,
		burst:    float64(burst),
		maxKeys:  defaultMaxTrackedIPs,
		staleTTL: defaultStaleBucket,
		now:      time.Now,
		buckets:  make(map[string]*tokenBucket),
	}
}

// Allow consumes one token for key and reports whether the request is permitted.
func (l *IPRateLimiter) Allow(key string) bool {
	if l == nil {
		return true
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.refillLocked(key, now, true)
	if b.tokens < 1.0 {
		return false
	}
	b.tokens -= 1.0
	return true
}

// IsExhausted reports whether key currently has fewer than 1 token without
// consuming a token. Useful for gating invalid-lookup penalties without
// penalizing valid requests from shared NAT IPs.
func (l *IPRateLimiter) IsExhausted(key string) bool {
	if l == nil {
		return false
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.refillLocked(key, now, false)
	if b == nil {
		return false
	}
	return b.tokens < 1.0
}

// Penalize consumes one token for key (e.g. after an invalid lookup).
func (l *IPRateLimiter) Penalize(key string) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.refillLocked(key, now, true)
	if b.tokens >= 1.0 {
		b.tokens -= 1.0
	} else {
		b.tokens = 0
	}
}

// Refund restores one token for key (capped at burst). Pair with Allow for
// atomic lookup admission that never penalizes valid requests from shared NAT IPs.
func (l *IPRateLimiter) Refund(key string) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.refillLocked(key, now, false)
	if b == nil {
		return
	}
	b.tokens += 1.0
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
}

// ClientRateLimitIP resolves the client IP for rate limiting. It ignores
// forwarded headers unless the direct TCP peer is loopback (e.g. a local Caddy
// reverse proxy on 127.0.0.1 / ::1), preventing external X-Forwarded-For spoofing.
func ClientRateLimitIP(c *gin.Context) string {
	remote := strings.TrimSpace(c.RemoteIP())
	if remoteAddr, err := netip.ParseAddr(remote); err == nil {
		remoteAddr = remoteAddr.Unmap()
		if !remoteAddr.IsLoopback() {
			return remoteAddr.String()
		}
		if xri := strings.TrimSpace(c.GetHeader("X-Real-IP")); xri != "" {
			if addr, err := netip.ParseAddr(xri); err == nil {
				return addr.Unmap().String()
			}
		}
		if xff := strings.TrimSpace(c.GetHeader("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				if addr, err := netip.ParseAddr(cand); err == nil {
					addr = addr.Unmap()
					if !addr.IsLoopback() {
						return addr.String()
					}
				}
			}
		}
		return remoteAddr.String()
	}
	return remote
}

// RetryAfterSeconds returns a conservative Retry-After hint in whole seconds.
func (l *IPRateLimiter) RetryAfterSeconds() int {
	if l == nil || l.rate <= 0 {
		return 1
	}
	secs := int(1.0/l.rate + 0.999)
	if secs < 1 {
		return 1
	}
	return secs
}

func (l *IPRateLimiter) refillLocked(key string, now time.Time, create bool) *tokenBucket {
	b, ok := l.buckets[key]
	if !ok {
		if !create {
			return nil
		}
		if len(l.buckets) >= l.maxKeys {
			l.evictStaleLocked(now)
		}
		b = &tokenBucket{tokens: l.burst, lastSeen: now}
		l.buckets[key] = b
		return b
	}
	elapsed := now.Sub(b.lastSeen).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.lastSeen = now
	}
	return b
}

func (l *IPRateLimiter) evictStaleLocked(now time.Time) {
	for k, b := range l.buckets {
		if now.Sub(b.lastSeen) > l.staleTTL {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) >= l.maxKeys {
		// Evict oldest half if under active flood.
		target := l.maxKeys / 2
		for k := range l.buckets {
			delete(l.buckets, k)
			if len(l.buckets) <= target {
				break
			}
		}
	}
}

// WithIPRateLimit enforces limiter on the client IP before executing downstream
// handlers (such as bcrypt verification on /admin/auth/signin or /signup).
func WithIPRateLimit(limiter *IPRateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if limiter != nil && !limiter.Allow(ClientRateLimitIP(c)) {
			c.Header("Retry-After", strconv.Itoa(limiter.RetryAfterSeconds()))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": gin.H{
					"code":    "rate_limit_exceeded",
					"message": "Too many requests. Please try again shortly.",
				},
			})
			return
		}
		c.Next()
	}
}
