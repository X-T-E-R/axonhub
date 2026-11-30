package biz

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/portalsubscription"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
)

const (
	LabGroupRen = "ren-group"
	LabGroupCao = "cao-group"

	labTagRen = "我们组"
	labTagCao = "共享曹"
)

// labGroupChannelTag maps a canonical self-service lab group slug to its
// required project channel tag.
func labGroupChannelTag(cohort string) (string, bool) {
	switch cohort {
	case LabGroupRen:
		return labTagRen, true
	case LabGroupCao:
		return labTagCao, true
	default:
		return "", false
	}
}

// isLabGroupChannelTag reports whether tag is one of the managed lab group tags.
func isLabGroupChannelTag(tag string) bool {
	return tag == labTagRen || tag == labTagCao
}

// NormalizeSelfServiceLabGroup strictly validates user-supplied lab group values
// against the allowed whitelist ("ren-group" or "cao-group").
func NormalizeSelfServiceLabGroup(raw string) (cohort string, channelTag string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case LabGroupRen:
		return LabGroupRen, labTagRen, true
	case LabGroupCao:
		return LabGroupCao, labTagCao, true
	default:
		return "", "", false
	}
}

// migrateLabGroupKeyProfiles replaces managed lab group channel tags on a
// personal portal API key with targetProject's defaults while preserving
// non-lab tags, model mappings, quotas, and still-authorized model limits.
func migrateLabGroupKeyProfiles(existing *objects.APIKeyProfiles, targetProject *ent.Project) *objects.APIKeyProfiles {
	targetTags, matchMode := projectChannelTagDefaults(targetProject)
	var allowedModels []string
	hasProjectModels := false
	if tp := targetProject.GetActiveProfile(); tp != nil && tp.ModelIDs != nil {
		allowedModels = *tp.ModelIDs
		hasProjectModels = true
	}

	profiles := existing.Clone()
	if profiles == nil || len(profiles.Profiles) == 0 {
		return &objects.APIKeyProfiles{
			ActiveProfile: "personal",
			Profiles: []objects.APIKeyProfile{{
				Name:                 "personal",
				ChannelTags:          targetTags,
				ChannelTagsMatchMode: matchMode,
			}},
		}
	}

	for i := range profiles.Profiles {
		prof := &profiles.Profiles[i]
		nextTags := make([]string, 0, len(prof.ChannelTags)+len(targetTags))
		for _, tag := range prof.ChannelTags {
			if isLabGroupChannelTag(tag) {
				continue
			}
			if !slices.Contains(nextTags, tag) {
				nextTags = append(nextTags, tag)
			}
		}
		for _, tag := range targetTags {
			if !slices.Contains(nextTags, tag) {
				nextTags = append(nextTags, tag)
			}
		}
		prof.ChannelTags = nextTags
		if len(nextTags) > 0 && prof.ChannelTagsMatchMode == "" {
			prof.ChannelTagsMatchMode = matchMode
			if prof.ChannelTagsMatchMode == "" {
				prof.ChannelTagsMatchMode = objects.ChannelTagsMatchModeAny
			}
		}
		if hasProjectModels && len(prof.ModelIDs) > 0 {
			filtered := make([]string, 0, len(prof.ModelIDs))
			for _, mid := range prof.ModelIDs {
				if slices.Contains(allowedModels, mid) {
					filtered = append(filtered, mid)
				}
			}
			prof.ModelIDs = filtered
		}
	}
	if profiles.ActiveProfile == "" && len(profiles.Profiles) > 0 {
		profiles.ActiveProfile = profiles.Profiles[0].Name
	}
	return profiles
}

// UpdateLabGroup switches the currently authenticated portal user between the
// allowed lab groups ("ren-group" / "cao-group") atomically. It updates:
//   - users.cohort
//   - user_projects membership (swapping only between managed lab group projects)
//   - non-deleted personal portal-managed api_keys (moving project_id + lab channel tags while keeping key secrets intact)
//   - portal_subscriptions (re-binding to target project with a freshly derived token digest)
//
// Existing personal API key secrets remain valid without interruption; callers
// using dynamic Kiki subscription URLs receive a refreshed URL for the target project.
func (s *PortalService) UpdateLabGroup(ctx context.Context, labGroup string) (*objects.PortalIdentity, error) {
	u, err := portalCurrentUser(ctx)
	if err != nil {
		return nil, err
	}
	if u.IsOwner || u.AccessMode != user.AccessModePortal {
		return nil, fmt.Errorf("lab group switching is only available for portal accounts")
	}
	targetCohort, targetTag, ok := NormalizeSelfServiceLabGroup(labGroup)
	if !ok {
		return nil, fmt.Errorf("invalid lab group")
	}

	bypassCtx := authz.WithSystemBypass(ctx, "portal-update-own-lab-group")
	var (
		updatedUser        *ent.User
		affectedKeySecrets []string
		changed            bool
	)

	err = s.RunInTransaction(bypassCtx, func(txCtx context.Context) error {
		client := s.entFromContext(txCtx)

		freshUser, uErr := client.User.Get(txCtx, u.ID)
		if uErr != nil {
			return fmt.Errorf("user unavailable")
		}
		if freshUser.Status != user.StatusActivated || freshUser.IsOwner || freshUser.AccessMode != user.AccessModePortal {
			return fmt.Errorf("lab group switching is only available for active portal accounts")
		}

		projects, pErr := client.Project.Query().
			Where(project.StatusEQ(project.StatusActive)).
			Order(ent.Asc(project.FieldID)).
			All(txCtx)
		if pErr != nil {
			return pErr
		}

		var (
			targetProj         *ent.Project
			otherLabProjectIDs []int
		)
		for _, cand := range projects {
			if ValidatePortalGroup(cand) != nil {
				continue
			}
			ap := cand.GetActiveProfile()
			if ap == nil {
				continue
			}
			if targetProj == nil && slices.Contains(ap.ChannelTags, targetTag) {
				targetProj = cand
				continue
			}
			if slices.ContainsFunc(ap.ChannelTags, isLabGroupChannelTag) {
				otherLabProjectIDs = append(otherLabProjectIDs, cand.ID)
			}
		}
		if targetProj == nil {
			return fmt.Errorf("target lab group is unavailable")
		}
		// Exclude targetProj.ID defensively in case a project carries both tags.
		otherLabProjectIDs = slices.DeleteFunc(otherLabProjectIDs, func(id int) bool { return id == targetProj.ID })

		if freshUser.Cohort != targetCohort {
			freshUser, uErr = client.User.UpdateOneID(freshUser.ID).SetCohort(targetCohort).Save(txCtx)
			if uErr != nil {
				return uErr
			}
			changed = true
		}

		// Ensure target membership and remove opposite lab-group membership(s).
		hasTargetMember, mErr := client.UserProject.Query().
			Where(userproject.UserIDEQ(freshUser.ID), userproject.ProjectIDEQ(targetProj.ID)).
			Exist(txCtx)
		if mErr != nil {
			return mErr
		}
		if !hasTargetMember {
			if err := client.UserProject.Create().
				SetUserID(freshUser.ID).
				SetProjectID(targetProj.ID).
				SetIsOwner(false).
				SetScopes([]string{}).
				Exec(txCtx); err != nil {
				return err
			}
			changed = true
		}
		if len(otherLabProjectIDs) > 0 {
			deleted, err := client.UserProject.Delete().
				Where(userproject.UserIDEQ(freshUser.ID), userproject.ProjectIDIn(otherLabProjectIDs...)).
				Exec(txCtx)
			if err != nil {
				return err
			}
			if deleted > 0 {
				changed = true
			}
		}

		// Migrate non-deleted personal portal-managed keys in otherLabProjectIDs
		// (and heal any lab-tag mismatch on keys already in targetProj).
		keysToInspect, kErr := client.APIKey.Query().
			Where(
				apikey.UserIDEQ(freshUser.ID),
				apikey.TypeEQ(apikey.TypePersonal),
				apikey.PortalManagedEQ(true),
			).
			All(txCtx)
		if kErr != nil {
			return kErr
		}

		now := time.Now()
		migratedEnabledKeyIDs := map[int]bool{}
		for _, k := range keysToInspect {
			inOtherLab := slices.Contains(otherLabProjectIDs, k.ProjectID)
			inTarget := k.ProjectID == targetProj.ID
			if !inOtherLab && !inTarget {
				continue
			}

			needsProjectMove := inOtherLab
			needsTagHeal := false
			if inTarget && k.Profiles != nil {
				for _, prof := range k.Profiles.Profiles {
					for _, tag := range prof.ChannelTags {
						if isLabGroupChannelTag(tag) && tag != targetTag {
							needsTagHeal = true
						}
					}
					if len(prof.ChannelTags) == 0 && targetTag != "" {
						needsTagHeal = true
					}
				}
			}

			if !needsProjectMove && !needsTagHeal {
				continue
			}

			if needsProjectMove {
				query, args := entsql.Dialect(client.Driver().Dialect()).
					Update(apikey.Table).
					Set(apikey.FieldProjectID, targetProj.ID).
					Set(apikey.FieldUpdatedAt, now).
					Where(entsql.And(
						entsql.EQ(apikey.FieldID, k.ID),
						entsql.EQ(apikey.FieldUserID, freshUser.ID),
						entsql.EQ(apikey.FieldPortalManaged, true),
					)).
					Query()
				if err := client.Driver().Exec(txCtx, query, args, nil); err != nil {
					return fmt.Errorf("migrate api key project: %w", err)
				}
			}

			updatedProfiles := migrateLabGroupKeyProfiles(k.Profiles, targetProj)
			if _, err := client.APIKey.UpdateOneID(k.ID).SetProfiles(updatedProfiles).Save(txCtx); err != nil {
				return fmt.Errorf("update api key profiles: %w", err)
			}
			if k.Status == apikey.StatusEnabled {
				migratedEnabledKeyIDs[k.ID] = true
			}
			affectedKeySecrets = append(affectedKeySecrets, k.Key)
			changed = true
		}

		// Re-bind dynamic portal subscription to targetProj with a freshly derived token.
		subs, sErr := client.PortalSubscription.Query().
			Where(portalsubscription.UserIDEQ(freshUser.ID)).
			Order(ent.Asc(portalsubscription.FieldID)).
			All(txCtx)
		if sErr != nil {
			return sErr
		}

		var (
			targetSub *ent.PortalSubscription
			oldSubs   []*ent.PortalSubscription
		)
		for _, sub := range subs {
			if sub.ProjectID == targetProj.ID {
				targetSub = sub
			} else if slices.Contains(otherLabProjectIDs, sub.ProjectID) {
				oldSubs = append(oldSubs, sub)
			}
		}

		var preferredKeyID int
		for _, oldSub := range oldSubs {
			if preferredKeyID == 0 && migratedEnabledKeyIDs[oldSub.APIKeyID] {
				preferredKeyID = oldSub.APIKeyID
			}
			if err := client.PortalSubscription.DeleteOneID(oldSub.ID).Exec(txCtx); err != nil {
				return fmt.Errorf("remove old lab subscription: %w", err)
			}
			changed = true
		}

		if targetSub == nil && preferredKeyID > 0 {
			if _, _, err := createPortalSubscriptionRowInTx(txCtx, client, s.system, s.portalLab, freshUser.ID, targetProj.ID, preferredKeyID); err != nil {
				return fmt.Errorf("create target lab subscription: %w", err)
			}
			changed = true
		}

		updatedUser = freshUser
		return nil
	})
	if err != nil {
		return nil, err
	}

	if changed {
		if s.users != nil {
			s.users.invalidateUserCache(bypassCtx, updatedUser.ID)
		}
		if s.keys != nil && len(affectedKeySecrets) > 0 {
			s.keys.invalidateAPIKeyCaches(bypassCtx, affectedKeySecrets...)
		}
		if s.auth != nil {
			s.afterCommit(ctx, func() {
				refreshCtx := context.Background()
				if refreshErr := s.auth.RefreshAuthorizationSnapshot(refreshCtx); refreshErr != nil {
					log.Warn(refreshCtx, "failed to refresh authorization snapshot after lab group switch", log.Cause(refreshErr))
				}
			})
		}
	}

	return &objects.PortalIdentity{
		ID:             updatedUser.ID,
		Email:          updatedUser.Email,
		FirstName:      updatedUser.FirstName,
		LastName:       updatedUser.LastName,
		PreferLanguage: updatedUser.PreferLanguage,
		AccessMode:     string(updatedUser.AccessMode),
		Avatar:         updatedUser.Avatar,
		HasPassword:    updatedUser.Password != OIDC_ONLY_PLACEHOLDER,
		Cohort:         updatedUser.Cohort,
	}, nil
}
