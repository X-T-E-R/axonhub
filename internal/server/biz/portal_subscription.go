package biz

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/portalsubscription"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/objects"
)

const (
	DefaultPortalPublicOrigin     = "https://kiki.zjuam.art"
	DefaultPortalDataOrigin       = "https://api.zjuam.art"
	DefaultSubscriptionSecretVer  = 1
	DefaultSubscriptionAPIKeyName = "Kiki Subscription"
)

var (
	ErrSubscriptionNotFound = errors.New("subscription not found")
)

// PortalLabConfig holds optional runtime configuration for the Lab Portal
// dynamic Kiki subscription pack, skill shelf, and HMAC secret pinning.
type PortalLabConfig struct {
	SubscriptionSecret string
	PublicOrigin       string
	DataOrigin         string
	BasePackPath       string
	SkillsDir          string
}

func (c PortalLabConfig) EffectivePublicOrigin() string {
	for _, candidate := range []string{
		c.PublicOrigin,
		os.Getenv("AXONHUB_PORTAL_PUBLIC_ORIGIN"),
	} {
		if trimmed := strings.TrimRight(strings.TrimSpace(candidate), "/"); trimmed != "" {
			if u, err := url.Parse(trimmed); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
				return trimmed
			}
		}
	}
	return DefaultPortalPublicOrigin
}

func (c PortalLabConfig) EffectiveDataOrigin() string {
	for _, candidate := range []string{
		c.DataOrigin,
		os.Getenv("AXONHUB_PORTAL_DATA_ORIGIN"),
	} {
		if trimmed := strings.TrimRight(strings.TrimSpace(candidate), "/"); trimmed != "" {
			if u, err := url.Parse(trimmed); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
				return trimmed
			}
		}
	}
	return DefaultPortalDataOrigin
}

func (c PortalLabConfig) EffectiveSubscriptionSecret() string {
	if s := strings.TrimSpace(c.SubscriptionSecret); s != "" {
		return s
	}
	return strings.TrimSpace(os.Getenv("AXONHUB_SUBSCRIPTION_HMAC_SECRET"))
}

// GenerateSubscriptionNonce returns 64 lowercase hex characters derived from 32
// cryptographically random bytes.
func GenerateSubscriptionNonce() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate subscription nonce: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// DeriveSubscriptionToken deterministically derives the 64-hex subscription
// token via HMAC-SHA256 without storing the raw token in the database.
func DeriveSubscriptionToken(secret []byte, version, userID, projectID, apiKeyID int, nonce string) string {
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "axonhub:kiki-sub:v%d:%d:%d:%d:%s", version, userID, projectID, apiKeyID, nonce)
	return hex.EncodeToString(mac.Sum(nil))
}

// SubscriptionTokenDigest returns the SHA-256 hex digest stored in DB for O(1)
// indexed lookups without persisting the raw bearer token.
func SubscriptionTokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// IsValidHex64 reports whether s is exactly 64 lowercase hexadecimal characters.
func IsValidHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func resolveSubscriptionSecret(ctx context.Context, system *SystemService, cfg PortalLabConfig, version int) ([]byte, error) {
	if version <= 0 {
		version = DefaultSubscriptionSecretVer
	}
	if explicit := cfg.EffectiveSubscriptionSecret(); explicit != "" {
		mac := hmac.New(sha256.New, []byte(explicit))
		fmt.Fprintf(mac, "axonhub:kiki-sub:explicit:v%d", version)
		return mac.Sum(nil), nil
	}
	if system != nil {
		jwtSecret, err := authz.RunWithSystemBypass(ctx, "portal-subscription-secret", func(bypassCtx context.Context) (string, error) {
			return system.SecretKey(bypassCtx)
		})
		if err == nil && jwtSecret != "" {
			mac := hmac.New(sha256.New, []byte(jwtSecret))
			fmt.Fprintf(mac, "axonhub:kiki-sub:jwt-fallback:v%d", version)
			return mac.Sum(nil), nil
		}
		if err != nil && !errors.Is(err, ErrSystemNotInitialized) {
			return nil, err
		}
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("axonhub:kiki-sub:uninitialized-fallback:v%d", version)))
	return sum[:], nil
}

// MaskPortalAPIKey masks a raw API key for display without exposing the secret.
func MaskPortalAPIKey(raw string) string {
	if len(raw) <= 8 {
		return "••••"
	}
	return raw[:3] + "••••" + raw[len(raw)-4:]
}

func maskPortalAPIKey(raw string) string {
	return MaskPortalAPIKey(raw)
}

func projectChannelTagDefaults(g *ent.Project) ([]string, objects.ChannelTagsMatchMode) {
	if g == nil {
		return nil, ""
	}
	p := g.GetActiveProfile()
	if p == nil || len(p.ChannelTags) == 0 {
		return nil, ""
	}
	tags := append([]string(nil), p.ChannelTags...)
	mode := p.ChannelTagsMatchMode
	if mode == "" {
		mode = objects.ChannelTagsMatchModeAny
	}
	return tags, mode
}

func buildSubscriptionView(origin, subToken string, key *ent.APIKey, cohort string, updatedAt time.Time) *objects.PortalSubscriptionView {
	subURL := origin + "/api/sub/" + subToken + ".tgz"
	return &objects.PortalSubscriptionView{
		SubscriptionURL: subURL,
		KikiSchemeURL:   "kiki://subscribe?url=" + url.QueryEscape(subURL),
		CLICommand:      fmt.Sprintf("kiki space subscribe %q", subURL),
		MaskedKey:       maskPortalAPIKey(key.Key),
		KeyID:           key.ID,
		Cohort:          cohort,
		UpdatedAt:       updatedAt,
	}
}

func createPortalSubscriptionKeyInTx(ctx context.Context, client *ent.Client, userID, projectID int, keyPrefix string) (*ent.APIKey, error) {
	if strings.TrimSpace(keyPrefix) == "" {
		keyPrefix = "ah"
	}
	secret, err := GenerateAPIKey(keyPrefix)
	if err != nil {
		return nil, err
	}
	var (
		channelTags []string
		matchMode   objects.ChannelTagsMatchMode
	)
	if proj, pErr := client.Project.Get(ctx, projectID); pErr == nil && proj != nil {
		channelTags, matchMode = projectChannelTagDefaults(proj)
	}
	return client.APIKey.Create().
		SetUserID(userID).
		SetProjectID(projectID).
		SetName(DefaultSubscriptionAPIKeyName).
		SetKey(secret).
		SetType(apikey.TypePersonal).
		SetPortalManaged(true).
		SetExposeUpstreamKeyQuota(false).
		SetScopes([]string{"read_channels", "write_requests"}).
		SetAllowedIps([]string{}).
		SetProfiles(&objects.APIKeyProfiles{
			ActiveProfile: "personal",
			Profiles: []objects.APIKeyProfile{{
				Name:                 "personal",
				ChannelTags:          channelTags,
				ChannelTagsMatchMode: matchMode,
			}},
		}).
		Save(ctx)
}

func createPortalSubscriptionRowInTx(ctx context.Context, client *ent.Client, system *SystemService, cfg PortalLabConfig, userID, projectID, apiKeyID int) (*ent.PortalSubscription, string, error) {
	nonce, err := GenerateSubscriptionNonce()
	if err != nil {
		return nil, "", err
	}
	secret, err := resolveSubscriptionSecret(ctx, system, cfg, DefaultSubscriptionSecretVer)
	if err != nil {
		return nil, "", err
	}
	token := DeriveSubscriptionToken(secret, DefaultSubscriptionSecretVer, userID, projectID, apiKeyID, nonce)
	row, err := client.PortalSubscription.Create().
		SetUserID(userID).
		SetProjectID(projectID).
		SetAPIKeyID(apiKeyID).
		SetNonce(nonce).
		SetSecretVersion(DefaultSubscriptionSecretVer).
		SetTokenDigest(SubscriptionTokenDigest(token)).
		Save(ctx)
	if err != nil {
		return nil, "", err
	}
	return row, token, nil
}

// ResolvedPortalSubscription carries the verified entities authorized to render
// a dynamic Kiki subscription archive.
type ResolvedPortalSubscription struct {
	Subscription *ent.PortalSubscription
	User         *ent.User
	Project      *ent.Project
	APIKey       *ent.APIKey
}

func (s *PortalService) apiKeyPrefix() string {
	if s.keys != nil && strings.TrimSpace(s.keys.keyPrefix) != "" {
		return s.keys.keyPrefix
	}
	return "ah"
}

// EnsureSubscription idempotently ensures the active portal user has a bound
// personal APIKey and PortalSubscription for projectID.
func (s *PortalService) EnsureSubscription(ctx context.Context, projectID int) (*objects.PortalSubscriptionView, error) {
	u, err := portalCurrentUser(ctx)
	if err != nil {
		return nil, err
	}
	if u.IsOwner {
		return nil, fmt.Errorf("owner cannot create portal-managed personal subscriptions")
	}
	if s.auth != nil && s.auth.AllowNoAuth {
		return nil, fmt.Errorf("disable anonymous API access before using portal subscriptions")
	}
	g, err := s.group(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("group unavailable")
	}
	if err := ValidatePortalGroup(g); err != nil {
		return nil, err
	}

	bypassCtx := authz.WithSystemBypass(ctx, "portal-ensure-subscription")
	var (
		subRow *ent.PortalSubscription
		keyRow *ent.APIKey
	)

	err = s.RunInTransaction(bypassCtx, func(txCtx context.Context) error {
		client := s.entFromContext(txCtx)
		existing, qErr := client.PortalSubscription.Query().
			Where(
				portalsubscription.UserIDEQ(u.ID),
				portalsubscription.ProjectIDEQ(projectID),
			).
			Only(txCtx)
		if qErr != nil && !ent.IsNotFound(qErr) {
			return qErr
		}

		if existing != nil {
			k, kErr := client.APIKey.Query().
				Where(
					apikey.IDEQ(existing.APIKeyID),
					apikey.UserIDEQ(u.ID),
					apikey.ProjectIDEQ(projectID),
					apikey.PortalManagedEQ(true),
					apikey.TypeEQ(apikey.TypePersonal),
				).
				Only(txCtx)
			if kErr == nil && k != nil {
				subRow = existing
				keyRow = k
				return nil
			}
			if kErr != nil && !ent.IsNotFound(kErr) {
				return kErr
			}
			// Bound key was soft-deleted or removed; rebind a fresh personal key and rotate digest.
			newKey, cErr := createPortalSubscriptionKeyInTx(txCtx, client, u.ID, projectID, s.apiKeyPrefix())
			if cErr != nil {
				return cErr
			}
			nonce, nErr := GenerateSubscriptionNonce()
			if nErr != nil {
				return nErr
			}
			secret, sErr := resolveSubscriptionSecret(txCtx, s.system, s.portalLab, DefaultSubscriptionSecretVer)
			if sErr != nil {
				return sErr
			}
			token := DeriveSubscriptionToken(secret, DefaultSubscriptionSecretVer, u.ID, projectID, newKey.ID, nonce)
			updated, uErr := client.PortalSubscription.UpdateOneID(existing.ID).
				SetAPIKeyID(newKey.ID).
				SetNonce(nonce).
				SetSecretVersion(DefaultSubscriptionSecretVer).
				SetTokenDigest(SubscriptionTokenDigest(token)).
				Save(txCtx)
			if uErr != nil {
				return uErr
			}
			subRow = updated
			keyRow = newKey
			return nil
		}

		newKey, cErr := createPortalSubscriptionKeyInTx(txCtx, client, u.ID, projectID, s.apiKeyPrefix())
		if cErr != nil {
			return cErr
		}
		created, _, cErr := createPortalSubscriptionRowInTx(txCtx, client, s.system, s.portalLab, u.ID, projectID, newKey.ID)
		if cErr != nil {
			return cErr
		}
		subRow = created
		keyRow = newKey
		return nil
	})
	if err != nil {
		return nil, err
	}

	secret, err := resolveSubscriptionSecret(bypassCtx, s.system, s.portalLab, subRow.SecretVersion)
	if err != nil {
		return nil, err
	}
	subToken := DeriveSubscriptionToken(secret, subRow.SecretVersion, subRow.UserID, subRow.ProjectID, subRow.APIKeyID, subRow.Nonce)
	return buildSubscriptionView(s.portalLab.EffectivePublicOrigin(), subToken, keyRow, u.Cohort, subRow.UpdatedAt), nil
}

// Subscription returns the current user's dynamic Kiki subscription view for
// projectID, creating the binding idempotently if needed.
func (s *PortalService) Subscription(ctx context.Context, projectID int) (*objects.PortalSubscriptionView, error) {
	return s.EnsureSubscription(ctx, projectID)
}

// RotateSubscription atomically rotates the subscription nonce and token digest.
// When rotateKey is true, the bound API key secret is also rotated in place.
func (s *PortalService) RotateSubscription(ctx context.Context, projectID int, rotateKey bool) (*objects.PortalSubscriptionView, error) {
	u, err := portalCurrentUser(ctx)
	if err != nil {
		return nil, err
	}
	if u.IsOwner {
		return nil, fmt.Errorf("owner cannot manage portal subscriptions")
	}
	g, err := s.group(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("group unavailable")
	}
	if err := ValidatePortalGroup(g); err != nil {
		return nil, err
	}

	if _, err := s.EnsureSubscription(ctx, projectID); err != nil {
		return nil, err
	}

	bypassCtx := authz.WithSystemBypass(ctx, "portal-rotate-subscription")
	var (
		subRow    *ent.PortalSubscription
		keyRow    *ent.APIKey
		oldSecret string
	)

	err = s.RunInTransaction(bypassCtx, func(txCtx context.Context) error {
		client := s.entFromContext(txCtx)
		existing, qErr := client.PortalSubscription.Query().
			Where(
				portalsubscription.UserIDEQ(u.ID),
				portalsubscription.ProjectIDEQ(projectID),
			).
			Only(txCtx)
		if qErr != nil {
			return qErr
		}
		k, kErr := client.APIKey.Get(txCtx, existing.APIKeyID)
		if kErr != nil {
			return kErr
		}
		if rotateKey {
			oldSecret = k.Key
			newSecret, gErr := GenerateAPIKey(s.apiKeyPrefix())
			if gErr != nil {
				return gErr
			}
			k, kErr = client.APIKey.UpdateOneID(k.ID).
				SetKey(newSecret).
				SetExposeUpstreamKeyQuota(false).
				Save(txCtx)
			if kErr != nil {
				return kErr
			}
		}

		nonce, nErr := GenerateSubscriptionNonce()
		if nErr != nil {
			return nErr
		}
		secret, sErr := resolveSubscriptionSecret(txCtx, s.system, s.portalLab, DefaultSubscriptionSecretVer)
		if sErr != nil {
			return sErr
		}
		token := DeriveSubscriptionToken(secret, DefaultSubscriptionSecretVer, existing.UserID, existing.ProjectID, k.ID, nonce)
		updated, uErr := client.PortalSubscription.UpdateOneID(existing.ID).
			SetNonce(nonce).
			SetSecretVersion(DefaultSubscriptionSecretVer).
			SetTokenDigest(SubscriptionTokenDigest(token)).
			Save(txCtx)
		if uErr != nil {
			return uErr
		}
		subRow = updated
		keyRow = k
		return nil
	})
	if err != nil {
		return nil, err
	}
	if rotateKey && oldSecret != "" && s.keys != nil {
		s.keys.invalidateAPIKeyCaches(bypassCtx, oldSecret)
		s.keys.invalidateAPIKeyCaches(bypassCtx, keyRow.Key)
	}

	secret, err := resolveSubscriptionSecret(bypassCtx, s.system, s.portalLab, subRow.SecretVersion)
	if err != nil {
		return nil, err
	}
	subToken := DeriveSubscriptionToken(secret, subRow.SecretVersion, subRow.UserID, subRow.ProjectID, subRow.APIKeyID, subRow.Nonce)
	return buildSubscriptionView(s.portalLab.EffectivePublicOrigin(), subToken, keyRow, u.Cohort, subRow.UpdatedAt), nil
}

// ResolveSubscriptionByToken authenticates a dynamic Kiki subscription token
// against live user, project, membership, API key, and HMAC state.
func (s *PortalService) ResolveSubscriptionByToken(ctx context.Context, rawToken string) (*ResolvedPortalSubscription, error) {
	if !IsValidHex64(rawToken) {
		return nil, ErrSubscriptionNotFound
	}
	bypassCtx := authz.WithSystemBypass(ctx, "portal-resolve-subscription-token")
	client := s.entFromContext(bypassCtx)
	digest := SubscriptionTokenDigest(rawToken)

	sub, err := client.PortalSubscription.Query().
		Where(portalsubscription.TokenDigestEQ(digest)).
		WithUser().
		WithProject().
		WithAPIKey().
		Only(bypassCtx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrSubscriptionNotFound
		}
		return nil, err
	}

	u := sub.Edges.User
	g := sub.Edges.Project
	k := sub.Edges.APIKey
	if u == nil || u.DeletedAt != 0 || u.Status != user.StatusActivated || u.AccessMode != user.AccessModePortal || u.IsOwner {
		return nil, ErrSubscriptionNotFound
	}
	if g == nil || g.DeletedAt != 0 || g.Status != project.StatusActive || ValidatePortalGroup(g) != nil {
		return nil, ErrSubscriptionNotFound
	}
	if k == nil || k.DeletedAt != 0 || k.Status != apikey.StatusEnabled || !k.PortalManaged || k.Type != apikey.TypePersonal || k.UserID != u.ID || k.ProjectID != g.ID {
		return nil, ErrSubscriptionNotFound
	}

	member, err := client.UserProject.Query().
		Where(
			userproject.UserIDEQ(u.ID),
			userproject.ProjectIDEQ(g.ID),
		).
		Exist(bypassCtx)
	if err != nil {
		return nil, err
	}
	if !member {
		return nil, ErrSubscriptionNotFound
	}

	secret, err := resolveSubscriptionSecret(bypassCtx, s.system, s.portalLab, sub.SecretVersion)
	if err != nil {
		return nil, err
	}
	expected := DeriveSubscriptionToken(secret, sub.SecretVersion, sub.UserID, sub.ProjectID, sub.APIKeyID, sub.Nonce)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(rawToken)) != 1 {
		return nil, ErrSubscriptionNotFound
	}

	// Attach project edge so GroupAllowsModel / KeyAllowsModel evaluate against current state.
	k.Edges.Project = g
	return &ResolvedPortalSubscription{
		Subscription: sub,
		User:         u,
		Project:      g,
		APIKey:       k,
	}, nil
}
