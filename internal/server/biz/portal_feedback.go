package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/system"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/scopes"
)

const (
	SystemKeyPortalFeedbackPrefix = "portal_feedback:"
	portalFeedbackMemberMaxItems  = 20
	portalFeedbackAdminDefaultMax = 100
	portalFeedbackAdminHardMax    = 500
)

var (
	ErrInvalidPortalFeedback   = errors.New("invalid portal feedback payload")
	ErrPortalFeedbackNotFound  = errors.New("portal feedback not found")
	ErrPortalFeedbackForbidden = errors.New("permission denied")

	allowedPortalFeedbackCategories = map[string]bool{
		"install":       true,
		"model":         true,
		"codex_harness": true,
		"suggestion":    true,
	}

	allowedPortalFeedbackStatuses = map[string]bool{
		"open":     true,
		"resolved": true,
	}

	ahSecretRedactRe  = regexp.MustCompile(`ah-[A-Za-z0-9_-]{8,}`)
	skSecretRedactRe  = regexp.MustCompile(`sk-[A-Za-z0-9_-]{8,}`)
	subTokenRedactRe  = regexp.MustCompile(`(/api/sub/)[A-Fa-f0-9]{16,}(\.tgz)`)
	feedbackKeySafeRe = regexp.MustCompile(`^[0-9]{13}_[a-f0-9]{4,16}$`)
)

// PortalFeedbackItem represents one persisted bug report or feature feedback item.
type PortalFeedbackItem struct {
	ID         string    `json:"id"`
	UserID     int       `json:"userId"`
	UserEmail  string    `json:"userEmail"`
	UserName   string    `json:"userName"`
	Cohort     string    `json:"cohort,omitempty"`
	Category   string    `json:"category"`
	Content    string    `json:"content"`
	Contact    string    `json:"contact,omitempty"`
	Status     string    `json:"status"`
	AdminReply string    `json:"adminReply,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// SubmitPortalFeedbackInput is the member payload for POST /portal/feedback.
type SubmitPortalFeedbackInput struct {
	Category string `json:"category"`
	Content  string `json:"content"`
	Contact  string `json:"contact"`
}

// AdminUpdatePortalFeedbackInput is the admin payload for PATCH /admin/portal/feedback/:id.
type AdminUpdatePortalFeedbackInput struct {
	Status     *string `json:"status"`
	AdminReply *string `json:"adminReply"`
}

// RedactPortalFeedbackSecrets strips accidentally pasted personal API keys (`ah-...`, `sk-...`)
// and subscription tokens (`/api/sub/<hex>.tgz`) before persisting feedback text.
func RedactPortalFeedbackSecrets(raw string) string {
	if raw == "" {
		return ""
	}
	out := ahSecretRedactRe.ReplaceAllString(raw, "ah-[REDACTED]")
	out = skSecretRedactRe.ReplaceAllString(out, "sk-[REDACTED]")
	out = subTokenRedactRe.ReplaceAllString(out, "${1}[REDACTED]${2}")
	return out
}

func generatePortalFeedbackID(now time.Time) (string, error) {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate feedback id: %w", err)
	}
	return fmt.Sprintf("%013d_%s", now.UTC().UnixMilli(), hex.EncodeToString(buf)), nil
}

func formatPortalUserDisplayName(u *ent.User) string {
	if u == nil {
		return ""
	}
	ln := strings.TrimSpace(u.LastName)
	fn := strings.TrimSpace(u.FirstName)
	if ln == "" && fn == "" {
		return u.Email
	}
	if ln == fn {
		return ln
	}
	// Keep CJK names compact without space, while separating ASCII names cleanly.
	hasASCIIOnly := true
	for _, r := range ln + fn {
		if r > 0x7f {
			hasASCIIOnly = false
			break
		}
	}
	if hasASCIIOnly && ln != "" && fn != "" {
		return fn + " " + ln
	}
	return ln + fn
}

// SubmitFeedback persists a new member bug report / feedback record as an atomic ent.System row.
func (s *PortalService) SubmitFeedback(ctx context.Context, input SubmitPortalFeedbackInput) (*PortalFeedbackItem, error) {
	u, err := portalCurrentUser(ctx)
	if err != nil {
		return nil, err
	}

	category := strings.ToLower(strings.TrimSpace(input.Category))
	if category == "" {
		category = "install"
	}
	if !allowedPortalFeedbackCategories[category] {
		return nil, fmt.Errorf("%w: unsupported category %q", ErrInvalidPortalFeedback, input.Category)
	}

	content := strings.TrimSpace(input.Content)
	contentRunes := utf8.RuneCountInString(content)
	if contentRunes < 5 || contentRunes > 2000 {
		return nil, fmt.Errorf("%w: content must be between 5 and 2000 characters", ErrInvalidPortalFeedback)
	}

	contact := strings.TrimSpace(input.Contact)
	if utf8.RuneCountInString(contact) > 100 {
		return nil, fmt.Errorf("%w: contact must be at most 100 characters", ErrInvalidPortalFeedback)
	}

	now := time.Now().UTC()
	id, err := generatePortalFeedbackID(now)
	if err != nil {
		return nil, err
	}

	item := &PortalFeedbackItem{
		ID:        id,
		UserID:    u.ID,
		UserEmail: u.Email,
		UserName:  formatPortalUserDisplayName(u),
		Cohort:    strings.TrimSpace(u.Cohort),
		Category:  category,
		Content:   RedactPortalFeedbackSecrets(content),
		Contact:   RedactPortalFeedbackSecrets(contact),
		Status:    "open",
		CreatedAt: now,
		UpdatedAt: now,
	}

	encoded, err := json.Marshal(item)
	if err != nil {
		return nil, err
	}

	bypassCtx := authz.WithSystemBypass(ctx, "portal-submit-feedback")
	_, err = s.entFromContext(bypassCtx).System.Create().
		SetKey(SystemKeyPortalFeedbackPrefix + id).
		SetValue(string(encoded)).
		Save(bypassCtx)
	if err != nil {
		return nil, err
	}
	return item, nil
}

// ListMyFeedback returns up to the 20 newest feedback items submitted by the current user only.
func (s *PortalService) ListMyFeedback(ctx context.Context) ([]*PortalFeedbackItem, error) {
	u, err := portalCurrentUser(ctx)
	if err != nil {
		return nil, err
	}

	bypassCtx := authz.WithSystemBypass(ctx, "portal-list-own-feedback")
	rows, err := s.entFromContext(bypassCtx).System.Query().
		Where(system.KeyHasPrefix(SystemKeyPortalFeedbackPrefix)).
		Order(ent.Desc(system.FieldKey)).
		All(bypassCtx)
	if err != nil {
		return nil, err
	}

	items := make([]*PortalFeedbackItem, 0, 8)
	for _, row := range rows {
		var item PortalFeedbackItem
		if err := json.Unmarshal([]byte(row.Value), &item); err != nil {
			continue
		}
		if item.UserID != u.ID {
			continue
		}
		items = append(items, &item)
		if len(items) >= portalFeedbackMemberMaxItems {
			break
		}
	}
	return items, nil
}

func requirePortalFeedbackAdmin(ctx context.Context, write bool) error {
	u, ok := contexts.GetUser(ctx)
	if !ok || u == nil || u.Status != user.StatusActivated || u.AccessMode == user.AccessModePortal {
		return ErrPortalFeedbackForbidden
	}
	reqScope := scopes.ScopeReadSettings
	if write {
		reqScope = scopes.ScopeWriteSettings
	}
	if !u.IsOwner && !scopes.HasSystemScope(u, reqScope) {
		return ErrPortalFeedbackForbidden
	}
	return nil
}

// AdminListFeedback lists all member feedback items in reverse chronological order.
func (s *PortalService) AdminListFeedback(ctx context.Context, statusFilter string, limit int) ([]*PortalFeedbackItem, error) {
	if err := requirePortalFeedbackAdmin(ctx, false); err != nil {
		return nil, err
	}
	status := strings.ToLower(strings.TrimSpace(statusFilter))
	if status != "" && !allowedPortalFeedbackStatuses[status] {
		return nil, fmt.Errorf("%w: invalid status filter %q", ErrInvalidPortalFeedback, statusFilter)
	}
	if limit <= 0 {
		limit = portalFeedbackAdminDefaultMax
	}
	if limit > portalFeedbackAdminHardMax {
		limit = portalFeedbackAdminHardMax
	}

	bypassCtx := authz.WithSystemBypass(ctx, "admin-list-portal-feedback")
	rows, err := s.entFromContext(bypassCtx).System.Query().
		Where(system.KeyHasPrefix(SystemKeyPortalFeedbackPrefix)).
		Order(ent.Desc(system.FieldKey)).
		All(bypassCtx)
	if err != nil {
		return nil, err
	}

	items := make([]*PortalFeedbackItem, 0, min(len(rows), limit))
	for _, row := range rows {
		var item PortalFeedbackItem
		if err := json.Unmarshal([]byte(row.Value), &item); err != nil {
			continue
		}
		if status != "" && item.Status != status {
			continue
		}
		items = append(items, &item)
		if len(items) >= limit {
			break
		}
	}
	return items, nil
}

// AdminUpdateFeedback updates a feedback item's status (`open` | `resolved`) and/or `adminReply`.
func (s *PortalService) AdminUpdateFeedback(ctx context.Context, rawID string, input AdminUpdatePortalFeedbackInput) (*PortalFeedbackItem, error) {
	if err := requirePortalFeedbackAdmin(ctx, true); err != nil {
		return nil, err
	}

	cleanID := strings.TrimPrefix(strings.TrimSpace(rawID), SystemKeyPortalFeedbackPrefix)
	if !feedbackKeySafeRe.MatchString(cleanID) {
		return nil, ErrPortalFeedbackNotFound
	}

	if input.Status != nil {
		st := strings.ToLower(strings.TrimSpace(*input.Status))
		if !allowedPortalFeedbackStatuses[st] {
			return nil, fmt.Errorf("%w: unsupported status %q", ErrInvalidPortalFeedback, *input.Status)
		}
	}
	if input.AdminReply != nil && utf8.RuneCountInString(strings.TrimSpace(*input.AdminReply)) > 2000 {
		return nil, fmt.Errorf("%w: adminReply must be at most 2000 characters", ErrInvalidPortalFeedback)
	}

	bypassCtx := authz.WithSystemBypass(ctx, "admin-update-portal-feedback")
	row, err := s.entFromContext(bypassCtx).System.Query().
		Where(system.KeyEQ(SystemKeyPortalFeedbackPrefix + cleanID)).
		Only(bypassCtx)
	if ent.IsNotFound(err) {
		return nil, ErrPortalFeedbackNotFound
	}
	if err != nil {
		return nil, err
	}

	var item PortalFeedbackItem
	if err := json.Unmarshal([]byte(row.Value), &item); err != nil {
		return nil, err
	}

	if input.Status != nil {
		item.Status = strings.ToLower(strings.TrimSpace(*input.Status))
	}
	if input.AdminReply != nil {
		item.AdminReply = RedactPortalFeedbackSecrets(strings.TrimSpace(*input.AdminReply))
	}
	item.UpdatedAt = time.Now().UTC()

	encoded, err := json.Marshal(&item)
	if err != nil {
		return nil, err
	}
	if _, err := row.Update().SetValue(string(encoded)).Save(bypassCtx); err != nil {
		return nil, err
	}
	return &item, nil
}
