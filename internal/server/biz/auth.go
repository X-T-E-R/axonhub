package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/fx"
	"golang.org/x/crypto/bcrypt"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

const OIDC_ONLY_PLACEHOLDER = "!OIDC_SSO_ONLY!"

// HashPassword hashes a password using bcrypt.
func HashPassword(password string) (string, error) {
	if password == OIDC_ONLY_PLACEHOLDER {
		return OIDC_ONLY_PLACEHOLDER, nil
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("failed to hash password: %w", err)
	}

	return hex.EncodeToString(hashedPassword), nil
}

// VerifyPassword verifies a password against a hash.
func VerifyPassword(hashedPassword, password string) error {
	if hashedPassword == OIDC_ONLY_PLACEHOLDER {
		return ErrOIDCLoginRequired
	}

	decodedHashedPassword, err := hex.DecodeString(hashedPassword)
	if err != nil {
		return fmt.Errorf("failed to decode hashed password: %w", err)
	}

	return bcrypt.CompareHashAndPassword(decodedHashedPassword, []byte(password))
}

type AuthServiceParams struct {
	fx.In

	SystemService *SystemService
	APIKeyService *APIKeyService
	UserService   *UserService
	OIDCService   *OIDCService
	Ent           *ent.Client
	AllowNoAuth   bool            `name:"allow_no_auth"`
	PortalLab     PortalLabConfig `optional:"true"`
	CacheConfig   xcache.Config
}

func NewAuthService(params AuthServiceParams) *AuthService {
	service := &AuthService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		SystemService: params.SystemService,
		APIKeyService: params.APIKeyService,
		UserService:   params.UserService,
		OIDCService:   params.OIDCService,
		AllowNoAuth:   params.AllowNoAuth,
		PortalLab:     params.PortalLab,
		authSnapshot:  &authSnapshotSyncer{primary: observationPrimaryClient(params.Ent), cacheConfig: params.CacheConfig},
	}
	refresh := func(ctx context.Context) {
		if err := service.RefreshAuthorizationSnapshot(ctx); err != nil {
			log.Warn(ctx, "failed to refresh authorization snapshot after mutation", log.Cause(err))
		}
	}
	if params.APIKeyService != nil {
		params.APIKeyService.authRefresh = refresh
	}
	if params.APIKeyService != nil && params.APIKeyService.ProjectService != nil {
		params.APIKeyService.ProjectService.authRefresh = refresh
	}
	if params.UserService != nil {
		params.UserService.authRefresh = refresh
	}
	return service
}

type AuthService struct {
	*AbstractService

	SystemService *SystemService
	APIKeyService *APIKeyService
	UserService   *UserService
	OIDCService   *OIDCService
	AllowNoAuth   bool
	PortalLab     PortalLabConfig
	authSnapshot  *authSnapshotSyncer
}

func (s *AuthService) Start(ctx context.Context) error {
	if s.AllowNoAuth {
		portalEnabled, err := s.PortalEnabled(ctx)
		if err != nil {
			return err
		}
		if !portalEnabled {
			if _, err := authz.RunWithSystemBypass(ctx, "auth-noauth-startup", func(bypassCtx context.Context) (*ent.APIKey, error) {
				return s.APIKeyService.EnsureNoAuthAPIKey(bypassCtx)
			}); err != nil {
				return fmt.Errorf("ensure noauth API key: %w", err)
			}
		}
	}
	if s.authSnapshot == nil {
		return nil
	}
	return s.authSnapshot.Start(ctx)
}

func (s *AuthService) RefreshAuthorizationSnapshot(ctx context.Context) error {
	if s.authSnapshot == nil {
		return nil
	}
	return s.authSnapshot.refreshNow(ctx)
}

func (s *AuthService) Stop() {
	if s.authSnapshot != nil {
		s.authSnapshot.Stop()
	}
}

// GenerateSecretKey generates a random secret key for JWT.
func GenerateSecretKey() (string, error) {
	bytes := make([]byte, 32) // 256 bits

	_, err := rand.Read(bytes)
	if err != nil {
		return "", fmt.Errorf("failed to generate random bytes: %w", err)
	}

	return hex.EncodeToString(bytes), nil
}

// GenerateJWTToken generates a JWT token for a user.
func (s *AuthService) GenerateJWTToken(ctx context.Context, user *ent.User) (string, error) {
	secretKey, err := authz.RunWithSystemBypass(ctx, "auth-get-secret-key", func(bypassCtx context.Context) (string, error) {
		return s.SystemService.SecretKey(bypassCtx)
	})
	if err != nil {
		return "", fmt.Errorf("failed to get secret key: %w", err)
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": user.ID,
		"exp":     time.Now().Add(time.Hour * 24 * 7).Unix(), // 7 days
	})

	tokenString, err := token.SignedString([]byte(secretKey))
	if err != nil {
		return "", fmt.Errorf("failed to generate token: %w", err)
	}

	return tokenString, nil
}

// AuthenticateUser authenticates a user with email and password.
func (s *AuthService) AuthenticateUser(
	ctx context.Context,
	email, password string,
) (*ent.User, error) {
	u, err := authz.RunWithSystemBypass(ctx, "auth-lookup", func(bypassCtx context.Context) (*ent.User, error) {
		client := s.entFromContext(bypassCtx)

		// Keep exact legacy identities authoritative, including disabled accounts.
		// Only a missing exact identity may use the canonical portal email created
		// by invitation registration; old accounts retain their existing matching.
		u, err := client.User.Query().Where(user.EmailEQ(email)).WithRoles().Only(bypassCtx)
		canonical := strings.ToLower(email)
		if ent.IsNotFound(err) && canonical != email {
			return client.User.Query().
				Where(user.EmailEQ(canonical), user.AccessModeEQ(user.AccessModePortal)).
				WithRoles().Only(bypassCtx)
		}
		return u, err
	})
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("invalid email or password: %w", ErrInvalidPassword)
		}

		log.Error(ctx, "failed to get user", log.Cause(err))

		return nil, ErrInternal
	}

	if u.Status != user.StatusActivated {
		return nil, fmt.Errorf("invalid email or password: %w", ErrInvalidPassword)
	}

	if s.OIDCService != nil && s.OIDCService.IsUserRestrictedToOIDC(ctx, u) {
		return nil, ErrOIDCLoginRequired
	}

	err = VerifyPassword(u.Password, password)
	if err != nil {
		return nil, fmt.Errorf("invalid email or password %w", ErrInvalidPassword)
	}

	log.Debug(ctx, "user authenticated", log.Int("user_id", u.ID))

	return u, nil
}

// AuthenticateJWTToken validates a JWT token and returns the user.
func (s *AuthService) AuthenticateJWTToken(ctx context.Context, tokenString string) (*ent.User, error) {
	secretKey, err := authz.RunWithSystemBypass(ctx, "auth-get-secret-key", func(bypassCtx context.Context) (string, error) {
		return s.SystemService.SecretKey(bypassCtx)
	})
	if err != nil {
		if errors.Is(err, ErrSystemNotInitialized) {
			return nil, fmt.Errorf("%w: system not initialized", ErrInvalidJWT)
		}
		return nil, fmt.Errorf("failed to get secret key: %w", err)
	}

	token, err := jwt.Parse(tokenString, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("%w: unexpected signing method: %v", ErrInvalidJWT, token.Header["alg"])
		}

		return []byte(secretKey), nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: failed to parse jwt token: %w", ErrInvalidJWT, err)
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("%w: invalid token", ErrInvalidJWT)
	}

	userID, ok := claims["user_id"].(float64)
	if !ok {
		return nil, fmt.Errorf("%w: invalid token claims", ErrInvalidJWT)
	}

	u, err := authz.RunWithSystemBypass(ctx, "auth-lookup", func(bypassCtx context.Context) (*ent.User, error) {
		return s.entFromContext(bypassCtx).User.Query().Where(user.IDEQ(int(userID))).
			WithRoles().WithProjects().WithProjectUsers().WithOidcIdentities().Only(bypassCtx)
	})
	if err != nil {
		return nil, fmt.Errorf("%w: failed to get user: %w", ErrInvalidJWT, err)
	}

	if u.Status != user.StatusActivated {
		return nil, fmt.Errorf("%w: user not activated", ErrInvalidJWT)
	}

	return u, nil
}

func (s *AuthService) AuthenticateAPIKey(ctx context.Context, key string) (*ent.APIKey, error) {
	if s.authSnapshot != nil && s.authSnapshot.Active() && ent.TxFromContext(ctx) == nil {
		apiKey, err := s.authSnapshot.value.Load().lookup(key)
		if err == nil && apiKey.Type == apikey.TypeNoauth {
			return nil, ErrInvalidAPIKey
		}
		return apiKey, err
	}
	client := s.entFromContext(ctx)
	if client == nil && s.APIKeyService != nil {
		client = s.APIKeyService.entFromContext(ctx)
	}
	apiKey, err := RefreshAPIKeyAuthorization(ctx, client, key)
	if err != nil {
		return nil, fmt.Errorf("failed to get api key: %w", err)
	}

	if apiKey.Type == apikey.TypeNoauth {
		return nil, fmt.Errorf("noauth api key is only available when api auth is disabled: %w", ErrInvalidAPIKey)
	}

	return apiKey, nil
}

func (s *AuthService) AuthenticateNoAuth(ctx context.Context) (*ent.APIKey, error) {
	if !s.AllowNoAuth {
		return nil, fmt.Errorf("%w: API key required", ErrInvalidAPIKey)
	}
	if s.authSnapshot != nil && s.authSnapshot.Active() && ent.TxFromContext(ctx) == nil {
		snapshot := s.authSnapshot.value.Load()
		if snapshot.portalEnabled {
			return nil, fmt.Errorf("%w: anonymous API access conflicts with user portal", ErrInvalidAPIKey)
		}
		key, err := snapshot.lookup(NoAuthAPIKeyValue)
		if err != nil || key.Type != apikey.TypeNoauth {
			return nil, fmt.Errorf("%w: anonymous API key unavailable", ErrInvalidAPIKey)
		}
		return key, nil
	}

	enabled, err := s.PortalEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if enabled {
		return nil, fmt.Errorf("%w: anonymous API access conflicts with user portal", ErrInvalidAPIKey)
	}

	apiKey, err := authz.RunWithSystemBypass(ctx, "auth-noauth", func(bypassCtx context.Context) (*ent.APIKey, error) {
		return s.APIKeyService.EnsureNoAuthAPIKey(bypassCtx)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to ensure noauth api key: %w", err)
	}

	if apiKey.Status != apikey.StatusEnabled {
		return nil, fmt.Errorf("api key not enabled: %w", ErrInvalidAPIKey)
	}

	proj, err := apiKey.Project(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get api key project: %w", err)
	}

	if proj == nil || proj.Status != project.StatusActive {
		return nil, fmt.Errorf("api key project not valid: %w", ErrInvalidAPIKey)
	}

	return apiKey, nil
}
