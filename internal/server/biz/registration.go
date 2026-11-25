package biz

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/registrationinvite"
	"github.com/looplj/axonhub/internal/ent/system"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

const SystemKeyInvitationRegistration = "system_invitation_registration"

var (
	ErrRegistrationClosed = errors.New("invitation registration is closed")
	ErrRegistrationInvite = errors.New("invitation is invalid, expired or exhausted")
	ErrRegistrationInput  = errors.New("check your email, name and matching password (at least 8 characters, at most 72 bytes)")
	ErrRegistrationEmail  = errors.New("email is already registered")
	cohortSlugRe          = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// This global user-admission capability requires the existing system-level scope,
// not a project owner/scope injected by X-Project-ID.
func registrationAdmin(ctx context.Context, scope scopes.ScopeSlug) (*ent.User, error) {
	u, ok := contexts.GetUser(ctx)
	if !ok || u == nil || u.Status != user.StatusActivated || u.AccessMode == user.AccessModePortal {
		return nil, fmt.Errorf("permission denied")
	}
	if scopes.HasSystemScope(u, scope) {
		return u, nil
	}
	return nil, fmt.Errorf("permission denied")
}

func (s *AuthService) InvitationRegistrationEnabled(ctx context.Context) (bool, error) {
	if s.AllowNoAuth {
		return false, nil
	}
	ctx = authz.WithSystemBypass(ctx, "public-registration-status")
	row, err := s.entFromContext(ctx).System.Query().Where(system.KeyEQ(SystemKeyInvitationRegistration)).Only(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.Value == "true", nil
}

func (s *AuthService) SetInvitationRegistration(ctx context.Context, enabled bool) (bool, error) {
	if _, err := registrationAdmin(ctx, scopes.ScopeWriteSettings); err != nil {
		return false, err
	}
	if enabled && s.AllowNoAuth {
		return false, fmt.Errorf("disable anonymous API access before enabling registration")
	}
	value := "false"
	if enabled {
		value = "true"
	}
	if err := s.SystemService.setSystemValue(ctx, SystemKeyInvitationRegistration, value); err != nil {
		return false, err
	}
	return enabled, nil
}

func inviteDigest(code string) string {
	digest := sha256.Sum256([]byte(code))
	return hex.EncodeToString(digest[:])
}

func isValidInviteCodeToken(code string) bool {
	if len(code) < 4 || len(code) > 128 {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func inviteDTO(row *ent.RegistrationInvite) *objects.RegistrationInvite {
	status := "valid"
	switch {
	case row.Revoked:
		status = "revoked"
	case row.ExpiresAt != nil && !row.ExpiresAt.After(time.Now()):
		status = "expired"
	case row.UsedUses >= row.MaxUses:
		status = "used"
	case ValidatePortalGroup(row.Edges.Project) != nil:
		status = "unavailable"
	}
	name := ""
	if row.Edges.Project != nil {
		name = row.Edges.Project.Name
	}
	return &objects.RegistrationInvite{
		ID:        row.ID,
		ProjectID: row.ProjectID,
		GroupName: name,
		MaxUses:   row.MaxUses,
		UsedUses:  row.UsedUses,
		ExpiresAt: row.ExpiresAt,
		CreatedAt: row.CreatedAt,
		Status:    status,
		Cohort:    row.Cohort,
		Note:      row.Note,
	}
}

func (s *AuthService) CreateRegistrationInvite(ctx context.Context, input objects.RegistrationInviteInput) (*objects.GeneratedRegistrationInvite, error) {
	u, err := registrationAdmin(ctx, scopes.ScopeWriteUsers)
	if err != nil {
		return nil, err
	}
	if input.MaxUses < 1 || input.MaxUses > 10000 {
		return nil, fmt.Errorf("uses must be between 1 and 10000")
	}
	if input.ExpiresAt != nil && !input.ExpiresAt.After(time.Now()) {
		return nil, fmt.Errorf("expiry must be in the future")
	}
	cohort := strings.TrimSpace(input.Cohort)
	note := strings.TrimSpace(input.Note)
	if len(cohort) > 64 {
		return nil, fmt.Errorf("cohort must be at most 64 characters")
	}
	if len(note) > 256 {
		return nil, fmt.Errorf("note must be at most 256 characters")
	}
	ctx = authz.WithSystemBypass(ctx, "admin-create-registration-invite")
	client := s.entFromContext(ctx)
	g, err := client.Project.Get(ctx, input.ProjectID)
	if err != nil || ValidatePortalGroup(g) != nil {
		return nil, fmt.Errorf("group unavailable")
	}
	code := strings.TrimSpace(input.Code)
	if code != "" {
		if !isValidInviteCodeToken(code) {
			return nil, fmt.Errorf("custom invite code must be 4-128 characters using letters, digits, '_', '-', or '.'")
		}
	} else {
		random := make([]byte, 32)
		if _, err := rand.Read(random); err != nil {
			return nil, err
		}
		code = "axinv_" + base64.RawURLEncoding.EncodeToString(random)
	}
	row, err := client.RegistrationInvite.Create().
		SetDigest(inviteDigest(code)).
		SetProjectID(g.ID).
		SetCreatedByID(u.ID).
		SetMaxUses(input.MaxUses).
		SetNillableExpiresAt(input.ExpiresAt).
		SetCohort(cohort).
		SetNote(note).
		Save(ctx)
	if err != nil {
		if ent.IsConstraintError(err) {
			return nil, fmt.Errorf("invitation code already exists")
		}
		return nil, err
	}
	row.Edges.Project = g
	return &objects.GeneratedRegistrationInvite{Code: code, Invite: inviteDTO(row)}, nil
}

func (s *AuthService) RegistrationInvites(ctx context.Context) ([]*objects.RegistrationInvite, error) {
	if _, err := registrationAdmin(ctx, scopes.ScopeWriteUsers); err != nil {
		return nil, err
	}
	ctx = authz.WithSystemBypass(ctx, "admin-list-registration-invites")
	rows, err := s.entFromContext(ctx).RegistrationInvite.Query().WithProject().Order(ent.Desc(registrationinvite.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*objects.RegistrationInvite, 0, len(rows))
	for _, row := range rows {
		out = append(out, inviteDTO(row))
	}
	return out, nil
}

func (s *AuthService) RevokeRegistrationInvite(ctx context.Context, id int) (*objects.RegistrationInvite, error) {
	if _, err := registrationAdmin(ctx, scopes.ScopeWriteUsers); err != nil {
		return nil, err
	}
	ctx = authz.WithSystemBypass(ctx, "admin-revoke-registration-invite")
	row, err := s.entFromContext(ctx).RegistrationInvite.UpdateOneID(id).SetRevoked(true).Save(ctx)
	if err != nil {
		return nil, err
	}
	row.Edges.Project, err = row.QueryProject().Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	return inviteDTO(row), nil
}

func normalizeRegistrationNames(firstName, lastName, fullName string) (string, string) {
	first, last, full := strings.TrimSpace(firstName), strings.TrimSpace(lastName), strings.TrimSpace(fullName)
	if full != "" && (first == "" || last == "") {
		if parts := strings.Fields(full); len(parts) >= 2 {
			return strings.Join(parts[:len(parts)-1], " "), parts[len(parts)-1]
		}
		runes := []rune(full)
		if len(runes) >= 2 {
			return string(runes[1:]), string(runes[:1])
		}
		return full, full
	}
	return first, last
}

func resolveRegistrationCohort(inviteCohort, labGroup string) (string, bool) {
	raw := strings.TrimSpace(labGroup)
	if raw == "" {
		return inviteCohort, true
	}
	switch strings.ToLower(raw) {
	case "ren-group", "ren":
		return "ren-group", true
	case "cao-group", "cao":
		return "cao-group", true
	}
	switch raw {
	case "任老师组":
		return "ren-group", true
	case "曹老师组":
		return "cao-group", true
	}
	if cohortSlugRe.MatchString(raw) {
		return raw, true
	}
	return "", false
}

func resolveTargetRegistrationProject(ctx context.Context, client *ent.Client, row *ent.RegistrationInvite, chosenCohort string) (*ent.Project, string, error) {
	inviteCohort := strings.TrimSpace(row.Cohort)
	if (inviteCohort == "ren-group" || inviteCohort == "cao-group") && chosenCohort != "" && chosenCohort != inviteCohort {
		return nil, "", ErrRegistrationInput
	}
	finalCohort := inviteCohort
	if chosenCohort != "" {
		finalCohort = chosenCohort
	}

	var requiredTag string
	switch finalCohort {
	case "ren-group":
		requiredTag = "我们组"
	case "cao-group":
		requiredTag = "共享曹"
	}
	if requiredTag == "" {
		return row.Edges.Project, finalCohort, nil
	}

	if row.Edges.Project != nil && ValidatePortalGroup(row.Edges.Project) == nil {
		if p := row.Edges.Project.GetActiveProfile(); p != nil && slices.Contains(p.ChannelTags, requiredTag) {
			return row.Edges.Project, finalCohort, nil
		}
	}

	candidates, err := client.Project.Query().Where(project.StatusEQ(project.StatusActive)).Order(ent.Asc(project.FieldID)).All(ctx)
	if err != nil {
		return nil, "", err
	}
	for _, cand := range candidates {
		if ValidatePortalGroup(cand) != nil {
			continue
		}
		if p := cand.GetActiveProfile(); p != nil && slices.Contains(p.ChannelTags, requiredTag) {
			return cand, finalCohort, nil
		}
	}

	// Fail closed if the invite's default project explicitly belongs to the opposite group tag.
	if row.Edges.Project != nil {
		if p := row.Edges.Project.GetActiveProfile(); p != nil {
			if slices.Contains(p.ChannelTags, "我们组") || slices.Contains(p.ChannelTags, "共享曹") {
				return nil, "", ErrRegistrationInvite
			}
		}
	}
	return row.Edges.Project, finalCohort, nil
}

func (s *AuthService) RegisterWithInvite(ctx context.Context, input objects.RegistrationInput) error {
	input.Email = strings.ToLower(strings.TrimSpace(input.Email))
	input.FirstName, input.LastName = normalizeRegistrationNames(input.FirstName, input.LastName, input.FullName)
	chosenCohort, okCohort := resolveRegistrationCohort("", input.LabGroup)
	if !okCohort {
		return ErrRegistrationInput
	}
	email, err := mail.ParseAddress(input.Email)
	if err != nil || email.Address != input.Email || len(input.Email) > 254 || input.FirstName == "" || input.LastName == "" || len(input.FirstName) > 128 || len(input.LastName) > 128 || utf8.RuneCountInString(input.Password) < 8 || len(input.Password) > 72 || input.Password != input.ConfirmPassword || input.Password == OIDC_ONLY_PLACEHOLDER {
		return ErrRegistrationInput
	}
	input.InviteCode = strings.TrimSpace(input.InviteCode)
	if !isValidInviteCodeToken(input.InviteCode) {
		return ErrRegistrationInvite
	}
	enabled, err := s.InvitationRegistrationEnabled(ctx)
	if err != nil {
		return err
	}
	if !enabled {
		return ErrRegistrationClosed
	}
	// Hash before taking a transaction lock. The registration body and code are
	// never logged or put into a generic user-create input.
	hash, err := HashPassword(input.Password)
	if err != nil {
		return err
	}
	ctx = authz.WithSystemBypass(ctx, "public-invitation-registration")
	err = s.RunInTransaction(ctx, func(ctx context.Context) error {
		client := s.entFromContext(ctx)
		// First statement is a write, so SQLite obtains its writer lock before a
		// read snapshot. Server databases lock the same settings row. Closing the
		// switch and admitting users therefore have one transaction order.
		_, err := client.System.Update().Where(system.KeyEQ(SystemKeyInvitationRegistration)).SetUpdatedAt(time.Now()).Save(ctx)
		if err != nil {
			return err
		}
		setting, err := client.System.Query().Where(system.KeyEQ(SystemKeyInvitationRegistration)).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrRegistrationClosed
		}
		if err != nil {
			return err
		}
		if setting.Value != "true" {
			return ErrRegistrationClosed
		}
		now := time.Now()
		row, err := client.RegistrationInvite.Query().Where(registrationinvite.DigestEQ(inviteDigest(input.InviteCode)), registrationinvite.RevokedEQ(false), registrationinvite.Or(registrationinvite.ExpiresAtIsNil(), registrationinvite.ExpiresAtGT(now))).WithProject().Only(ctx)
		if ent.IsNotFound(err) {
			return ErrRegistrationInvite
		}
		if err != nil {
			return err
		}
		if row.UsedUses >= row.MaxUses || ValidatePortalGroup(row.Edges.Project) != nil {
			return ErrRegistrationInvite
		}
		// Compare-and-increment in the database, never a read/modify/write counter.
		n, err := client.RegistrationInvite.Update().Where(registrationinvite.IDEQ(row.ID), registrationinvite.UsedUsesEQ(row.UsedUses), registrationinvite.UsedUsesLT(row.MaxUses), registrationinvite.RevokedEQ(false), registrationinvite.Or(registrationinvite.ExpiresAtIsNil(), registrationinvite.ExpiresAtGT(now))).AddUsedUses(1).Save(ctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrRegistrationInvite
		}
		exists, err := client.User.Query().Where(user.EmailEqualFold(input.Email)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			return ErrRegistrationEmail
		}
		targetProj, finalCohort, err := resolveTargetRegistrationProject(ctx, client, row, chosenCohort)
		if err != nil {
			return err
		}
		if targetProj == nil || ValidatePortalGroup(targetProj) != nil {
			return ErrRegistrationInvite
		}
		u, err := client.User.Create().
			SetEmail(input.Email).
			SetPassword(hash).
			SetFirstName(input.FirstName).
			SetLastName(input.LastName).
			SetPreferLanguage("zh-CN").
			SetAccessMode(user.AccessModePortal).
			SetCohort(finalCohort).
			SetIsOwner(false).
			SetScopes([]string{}).
			Save(ctx)
		if ent.IsConstraintError(err) {
			return ErrRegistrationEmail
		}
		if err != nil {
			return err
		}
		if err := client.UserProject.Create().SetUserID(u.ID).SetProjectID(targetProj.ID).SetIsOwner(false).SetScopes([]string{}).Exec(ctx); err != nil {
			return err
		}
		keyPrefix := "ah"
		if s.APIKeyService != nil && strings.TrimSpace(s.APIKeyService.keyPrefix) != "" {
			keyPrefix = s.APIKeyService.keyPrefix
		}
		subKey, err := createPortalSubscriptionKeyInTx(ctx, client, u.ID, targetProj.ID, keyPrefix)
		if err != nil {
			return err
		}
		if _, _, err := createPortalSubscriptionRowInTx(ctx, client, s.SystemService, s.PortalLab, u.ID, targetProj.ID, subKey.ID); err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		s.afterCommit(ctx, func() {
			refreshCtx := context.Background()
			if refreshErr := s.RefreshAuthorizationSnapshot(refreshCtx); refreshErr != nil {
				log.Warn(refreshCtx, "failed to refresh authorization snapshot after registration", log.Cause(refreshErr))
			}
		})
	}
	return err
}

func (s *AuthService) RegistrationGroups(ctx context.Context) ([]*objects.RegistrationGroup, error) {
	if _, err := registrationAdmin(ctx, scopes.ScopeWriteUsers); err != nil {
		return nil, err
	}
	ctx = authz.WithSystemBypass(ctx, "admin-registration-groups")
	rows, err := s.entFromContext(ctx).Project.Query().All(ctx)
	if err != nil {
		return nil, err
	}
	out := []*objects.RegistrationGroup{}
	for _, row := range rows {
		if ValidatePortalGroup(row) == nil {
			out = append(out, &objects.RegistrationGroup{ID: row.ID, Name: row.Name})
		}
	}
	return out, nil
}
