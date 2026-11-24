package biz

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/model"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/samber/lo"
)

func (s *PortalService) modelCatalogKey(ctx context.Context, projectID int, keyID *int) (*ent.APIKey, error) {
	g, err := s.group(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("group unavailable")
	}
	if ValidatePortalGroup(g) != nil {
		return nil, nil
	}
	key := &ent.APIKey{ProjectID: projectID, PortalManaged: true}
	key.Edges.Project = g
	if keyID != nil {
		key, err = s.ownKey(ctx, *keyID, false)
		if err != nil || key.ProjectID != projectID {
			return nil, fmt.Errorf("key unavailable")
		}
		if key.Status != apikey.StatusEnabled {
			return nil, nil
		}
		key.Edges.Project = g
	}
	return key, nil
}

func (s *PortalService) Models(ctx context.Context, projectID int, keyID *int, search *string, modelType *string) ([]*objects.PortalModel, error) {
	key, err := s.modelCatalogKey(ctx, projectID, keyID)
	if err != nil {
		return nil, err
	}
	if key == nil {
		return []*objects.PortalModel{}, nil
	}
	return s.modelsForKey(ctx, key, search, modelType)
}

func (s *PortalService) modelsForKey(ctx context.Context, key *ent.APIKey, search, modelType *string) ([]*objects.PortalModel, error) {
	u, _ := contexts.GetUser(ctx)
	hidePrice := u != nil && u.AccessMode == user.AccessModePortal
	ctx = authz.WithSystemBypass(contexts.WithAPIKey(ctx, key), "portal-available-models")
	available, err := s.models.ListEnabledModels(ctx)
	if err != nil {
		return nil, err
	}
	ids := lo.Map(available, func(m ModelFacade, _ int) string { return m.ID })
	if len(ids) == 0 {
		return []*objects.PortalModel{}, nil
	}
	if search != nil && len(*search) > 200 {
		return nil, fmt.Errorf("search too long")
	}
	for _, facade := range available {
		ids = append(ids, KeyMappedModel(key, facade.ID))
	}
	configured, err := s.entFromContext(ctx).Model.Query().Where(model.ModelIDIn(ids...), model.StatusEQ(model.StatusEnabled)).All(ctx)
	if err != nil {
		return nil, err
	}
	byID := lo.SliceToMap(configured, func(m *ent.Model) (string, *ent.Model) { return m.ModelID, m })
	out := make([]*objects.PortalModel, 0, len(available))
	channels := lo.Filter(s.models.channelService.GetEnabledChannels(), func(ch *Channel, _ int) bool { return KeyAllowsChannel(key, ch.ID, ch.Tags) })
	for _, facade := range available {
		m := byID[KeyMappedModel(key, facade.ID)]
		if m != nil {
			copy := *m
			copy.ModelID, copy.Name = facade.ID, facade.DisplayName
			if alias := byID[facade.ID]; alias != nil {
				copy.Name, copy.Icon, copy.Remark = alias.Name, alias.Icon, alias.Remark
			}
			m = &copy
		}
		// Channel-derived identifiers have no invented capabilities or price metadata.
		if m == nil {
			m = &ent.Model{ModelID: facade.ID, Name: facade.ID, Type: "unknown"}
		}
		if search != nil && !strings.Contains(strings.ToLower(m.ModelID+" "+m.Name), strings.ToLower(*search)) {
			continue
		}
		if modelType != nil && *modelType != "" && string(m.Type) != *modelType {
			continue
		}
		dto := &objects.PortalModel{ID: m.ModelID, Name: m.Name, Type: string(m.Type), Developer: m.Developer, Icon: m.Icon, Remark: m.Remark, APIFormats: []string{}}
		if card := m.ModelCard; card != nil {
			dto.Vision = card.Vision
			dto.ToolCall = card.ToolCall
			dto.Reasoning = card.Reasoning.Supported
			if card.Limit.Context > 0 {
				dto.ContextLength = lo.ToPtr(card.Limit.Context)
			}
			if card.Limit.Output > 0 {
				dto.MaxOutputTokens = lo.ToPtr(card.Limit.Output)
			}
		}
		connections, err := s.models.modelConnectionsForKey(ctx, key, facade.ID)
		if err != nil {
			return nil, err
		}
		var prices []*ent.ChannelModelPrice
		for _, conn := range connections {
			ch, found := lo.Find(channels, func(ch *Channel) bool { return ch.ID == conn.Channel.ID })
			if !found {
				continue
			}
			valid := false
			for _, entry := range conn.Models {
				if !GroupAllowsModel(key, entry.RequestModel) {
					continue
				}
				valid = true
				prices = append(prices, ch.cachedModelPrices[entry.RequestModel])
			}
			if !valid {
				continue
			}
			if IsRawHTTPChannel(ch.Channel) && !slices.Contains(dto.APIFormats, "http/raw") {
				dto.APIFormats = append(dto.APIFormats, "http/raw")
			}
			for _, ep := range ch.ResolveEndpoints() {
				if !slices.Contains(dto.APIFormats, ep.APIFormat) {
					dto.APIFormats = append(dto.APIFormats, ep.APIFormat)
				}
			}
		}
		if !hidePrice {
			dto.InputPrice, dto.OutputPrice = portalReferencePrices(prices)
		}
		sort.Strings(dto.APIFormats)
		if len(dto.APIFormats) > 0 {
			if strings.TrimSpace(dto.Developer) == "" {
				dto.Developer = inferPortalModelDeveloper(dto.ID, dto.APIFormats)
			}
			out = append(out, dto)
		}
	}
	return out, nil
}

// inferPortalModelDeveloper derives a stable family identifier for channel-backed
// models that have no explicit ent.Model row so portal views naturally group
// them without requiring display-only rows in the production models table.
func inferPortalModelDeveloper(modelID string, apiFormats []string) string {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	isRawOnly := len(apiFormats) > 0 && slices.IndexFunc(apiFormats, func(f string) bool { return f != "http/raw" }) == -1
	if isRawOnly ||
		strings.Contains(lower, "jev") ||
		strings.Contains(lower, "cloud-media") ||
		strings.Contains(lower, "image") ||
		strings.Contains(lower, "tripo") ||
		strings.Contains(lower, "tts") ||
		strings.Contains(lower, "audio") ||
		strings.Contains(lower, "video") ||
		lower == "exa" || lower == "tavily" {
		return "special"
	}
	switch {
	case strings.Contains(lower, "gemini"):
		return "google"
	case strings.Contains(lower, "gpt-") || strings.Contains(lower, "gpt_") || strings.HasPrefix(lower, "o3") || strings.HasPrefix(lower, "o4") || strings.Contains(lower, "codex"):
		return "openai"
	case strings.Contains(lower, "claude") || strings.Contains(lower, "opus") || strings.Contains(lower, "sonnet") || strings.Contains(lower, "haiku"):
		return "anthropic"
	case strings.Contains(lower, "swe-") || strings.Contains(lower, "devin") || strings.Contains(lower, "cognition"):
		return "cognition"
	case strings.Contains(lower, "deepseek"):
		return "deepseek"
	case strings.Contains(lower, "kimi") || strings.Contains(lower, "moonshot") || strings.HasPrefix(lower, "k3") || strings.Contains(lower, "/k3"):
		return "moonshot"
	case strings.Contains(lower, "qwen"):
		return "qwen"
	default:
		return ""
	}
}

func familyDisplayName(developer string) string {
	dev := strings.TrimSpace(developer)
	if dev == "" {
		return "Other"
	}
	switch strings.ToLower(dev) {
	case "google", "gemini":
		return "Google Gemini"
	case "openai":
		return "OpenAI"
	case "anthropic", "claude":
		return "Anthropic"
	case "deepseek":
		return "DeepSeek"
	case "moonshot", "kimi":
		return "Moonshot Kimi"
	case "cognition", "devin", "swe":
		return "SWE"
	case "qwen":
		return "Qwen"
	case "special":
		return "Special & Media"
	default:
		return dev
	}
}

func familyGroupKey(developer string) string {
	slug := sanitizeSeriesSlug(strings.TrimSpace(developer))
	if slug == "" || slug == "model" {
		return "other"
	}
	return slug
}

// ModelChannels groups eligible Portal models by developer/family rather than
// exposing raw internal channel names or upstream infrastructure identifiers.
func (s *PortalService) ModelChannels(ctx context.Context, projectID int, keyID *int, search, modelType *string) ([]*objects.PortalModelChannel, error) {
	key, err := s.modelCatalogKey(ctx, projectID, keyID)
	if err != nil {
		return nil, err
	}
	out := []*objects.PortalModelChannel{}
	if key == nil {
		return out, nil
	}
	models, err := s.modelsForKey(ctx, key, search, modelType)
	if err != nil {
		return nil, err
	}
	groups := map[string]*objects.PortalModelChannel{}
	for _, m := range models {
		if m == nil {
			continue
		}
		famKey := familyGroupKey(m.Developer)
		if groups[famKey] == nil {
			groups[famKey] = &objects.PortalModelChannel{
				ID:     "family-" + famKey,
				Name:   familyDisplayName(m.Developer),
				Models: []*objects.PortalModel{},
			}
			out = append(out, groups[famKey])
		}
		cp := *m
		cp.APIFormats = append([]string{}, m.APIFormats...)
		groups[famKey].Models = append(groups[famKey].Models, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// A reference unit price exists only when every eligible route has that same
// configured per-token price. Missing or tiered prices remain null, never zero.
func portalReferencePrices(prices []*ent.ChannelModelPrice) (*float64, *float64) {
	unit := func(code objects.PriceItemCode) *float64 {
		var value *float64
		for _, p := range prices {
			if p == nil {
				return nil
			}
			var price *float64
			for _, item := range p.Price.Items {
				if item.ItemCode == code && item.Pricing.Mode == objects.PricingModeUsagePerUnit && item.Pricing.UsagePerUnit != nil {
					price = lo.ToPtr(item.Pricing.UsagePerUnit.InexactFloat64())
				}
			}
			if price == nil {
				return nil
			}
			if value != nil && *value != *price {
				return nil
			}
			value = price
		}
		return value
	}
	return unit(objects.PriceItemCodeUsage), unit(objects.PriceItemCodeCompletion)
}
