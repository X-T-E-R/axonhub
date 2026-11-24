package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/system"
	"github.com/looplj/axonhub/internal/objects"
)

const SystemKeyPortalSettings = "system_portal_settings"

var portalSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,79}$`)

// storedPortalSettings wraps PortalSettings with explicit configuration flags
// so an administrator can intentionally save an empty list without triggering
// first-boot default seeding on subsequent reads.
type storedPortalSettings struct {
	Announcements              []*objects.PortalDocument         `json:"announcements"`
	Guides                     []*objects.PortalDocument         `json:"guides"`
	ModelSeries                []*objects.PortalModelSeriesRule  `json:"modelSeries,omitempty"`
	ModelSeriesConfigured      bool                              `json:"modelSeriesConfigured,omitempty"`
	AutoIncludeUnmatchedModels *bool                             `json:"autoIncludeUnmatchedModels,omitempty"`
	Onboarding                 *objects.PortalOnboardingSettings `json:"onboarding,omitempty"`
	OnboardingConfigured       bool                              `json:"onboardingConfigured,omitempty"`
}

func DefaultPortalModelSeries() []*objects.PortalModelSeriesRule {
	return []*objects.PortalModelSeriesRule{
		{
			Slug:          "g4n",
			Title:         "Gemini 4 Neon",
			Subtitle:      "主力默认 · 700k 全模态",
			Badge:         "主力推荐",
			ModelPatterns: []string{"gemini-4-neon", "gemini-4-neon*", "axon-message/gemini-4-neon"},
			WhenToUse:     "日常开发、论文精读、多模态看图/看视频与综合调研的首选默认模型。",
			ExpectedQuota: "当前阶段极充裕，接近无限（上游策略波动大，可能在一周内面临清算调整，日常主力放心用）",
			Published:     true,
			Order:         10,
		},
		{
			Slug:          "g4c",
			Title:         "Gemini 4 Carbon",
			Subtitle:      "旗舰慢思与原创审美 · 600k",
			Badge:         "旗舰慢思",
			ModelPatterns: []string{"gemini-4-carbon", "gemini-4-carbon*", "axon-message/gemini-4-carbon"},
			WhenToUse:     "开题破题、Storyline 构建、复杂实验设计与高审美原创表达。",
			ExpectedQuota: "同属 Gemini 池，当前充裕（单步较慢，适合开题破题、Storyline 与高审美立意）",
			Published:     true,
			Order:         20,
		},
		{
			Slug:          "g4h",
			Title:         "Gemini 4 Hydrogen",
			Subtitle:      "极速轻量扫描",
			Badge:         "极速轻量",
			ModelPatterns: []string{"gemini-4-hydrogen", "gemini-4-hydrogen*", "axon-message/gemini-4-hydrogen"},
			WhenToUse:     "大仓库批量粗筛、快速读文件、轻量问答与低延迟初筛。",
			ExpectedQuota: "当前充裕，适合批量粗筛、读文件与快速问答",
			Published:     true,
			Order:         30,
		},
		{
			Slug:          "sol",
			Title:         "GPT-6.2 Sol",
			Subtitle:      "深度严密推理 · 600k xhigh",
			Badge:         "长期稳定",
			ModelPatterns: []string{"gpt-6.2-sol", "gpt-6.2-sol*", "axon/gpt-6.2-sol"},
			WhenToUse:     "硬核算法、公式量纲核验、严密代码审查与模拟审稿挑刺。",
			ExpectedQuota: "长期稳定，单号每周约 6–7B tokens（适合硬核算法、公式量纲核验与模拟审稿挑刺）",
			Published:     true,
			Order:         40,
		},
		{
			Slug:          "luna",
			Title:         "GPT-6 Luna",
			Subtitle:      "高速全能工程与日常主力",
			Badge:         "12月底截止",
			ModelPatterns: []string{"gpt-6-luna", "gpt-6-luna*", "axon/gpt-6-luna"},
			WhenToUse:     "高频工程编码、长会话连续迭代、批量数据处理与日常辅助。",
			ExpectedQuota: "稳定放开使用（当前充裕窗口持续至 2026 年 12 月底截止）",
			Published:     true,
			Order:         50,
		},
		{
			Slug:          "swe",
			Title:         "SWE-2 / SWE-2 Flash",
			Subtitle:      "代码仓库定位与快速修补",
			Badge:         "工程专精",
			ModelPatterns: []string{"swe-2", "swe-2-flash", "devin/swe-2", "devin/swe-2-flash", "swe-2*"},
			WhenToUse:     "多文件代码库定位、补丁编写、重构与端到端单测修复。",
			ExpectedQuota: "共享工程池，按需用于代码定位与补丁编写",
			Published:     true,
			Order:         60,
		},
		{
			Slug:          "cmd-ds",
			Title:         "DeepSeek V4.1 Flash (CMD)",
			Subtitle:      "高速中文与代码 · 500k",
			Badge:         "高速中文",
			ModelPatterns: []string{"deepseek-v4-flash", "cmd/deepseek-v4.1-flash", "deepseek-v4*"},
			WhenToUse:     "高速中文资料整理、轻量脚本与高性价比日常推理。",
			ExpectedQuota: "共享池每月约 5B tokens",
			Published:     true,
			Order:         70,
		},
		{
			Slug:          "kimi",
			Title:         "Kimi K3.1 Pro",
			Subtitle:      "1M 超长上下文长文综述",
			Badge:         "1M 长文",
			ModelPatterns: []string{"k3.1-pro", "k3*", "kimi*"},
			WhenToUse:     "一次性塞入十几篇长综述或整本教材归纳、超长中文上下文精读。",
			ExpectedQuota: "双周期滚动窗口实时刷新（适合一次性塞入十几篇长综述/整本教材归纳）",
			Published:     true,
			Order:         80,
		},
		{
			Slug:          "opus",
			Title:         "Claude Opus 5.5",
			Subtitle:      "英文顶刊精修与复杂重构",
			Badge:         "余量较少",
			ModelPatterns: []string{"claude-opus-5-5", "claude-opus*"},
			WhenToUse:     "英文一区论文终稿润色、Rebuttal 精修或疑难架构点杀。",
			ExpectedQuota: "配额较少，请仅在英文一区终稿润色、Rebuttal 或疑难重构时点杀使用",
			Published:     true,
			Order:         90,
		},
	}
}

func DefaultPortalOnboarding() *objects.PortalOnboardingSettings {
	return &objects.PortalOnboardingSettings{
		HeroTitle:    "课题组 Kiki 统一接入与使用手册",
		HeroSubtitle: "一条专属订阅链接自动配齐全部模型、学术检索与每日热更新，国内直连无需代理。",
		// Leave download links empty until the operator configures real platform
		// installer URLs in Admin Portal Settings.
		Downloads: []*objects.PortalDownloadLink{},
		QuickstartSteps: []*objects.PortalOnboardingStep{
			{
				Title:       "安装并打开 Kiki 桌面端或 CLI",
				Description: "选择对应系统版本完成安装，无需手动填写任何 API Base URL 或搜索密钥。",
			},
			{
				Title:       "一键导入你的专属课题组订阅",
				Description: "点击上方「一键唤起 Kiki 导入」按钮，或在终端执行复制的订阅命令。",
				Code:        `kiki space subscribe "https://api.zjuam.art/api/sub/<your_sub_token>.tgz"`,
			},
			{
				Title:       "开始使用并保持每日自动更新",
				Description: "订阅默认选用 Gemini 4 Neon 主力模型，并自动通过 ETag 每日同步后台最新模型与配置。",
			},
		},
		WechatSteps: []*objects.PortalOnboardingStep{
			{
				Title:       "导入课题组订阅包",
				Description: "先完成上方 Kiki 订阅导入，内置的「Kiki」个人小助理角色将自动就绪。",
			},
			{
				Title:       "在 Kiki 中扫码绑定微信通道",
				Description: "打开「设置 → 通信信道（IM）」，新增 WeChat 通道并扫码登录；凭据仅保存在你本机，不上传服务器。",
			},
			{
				Title:       "将默认角色绑定为 Kiki",
				Description: "在微信会话设置中选择内置的「Kiki」小助理角色，手机发消息即可随时查论文、记待办、聊实验。",
			},
		},
		SkillsHint: "无需手动解压搬运，直接对 Kiki 说「帮我安装 <skill-slug> 技能」即可从课题组技能架按需拉取安装。",
	}
}

func DefaultPortalGuides() []*objects.PortalDocument {
	return []*objects.PortalDocument{
		{
			Slug:      "kiki-quickstart",
			Title:     "Kiki 3 步快速上手指南",
			Published: true,
			Pinned:    true,
			Order:     10,
			Markdown: strings.TrimSpace(`
## 3 步完成课题组 Kiki 配置

1. **安装 Kiki 客户端**：在门户首页下载对应系统安装包并启动。
2. **导入专属动态订阅**：在门户点击「一键唤起 Kiki」或复制订阅命令执行，系统会自动写入你的个人网关密钥、全部授权模型以及原生学术搜索（Exa / Tavily）。
3. **每日自动同步更新**：Kiki 会通过 ` + "`ETag`" + ` 定期检查订阅更新，管理员在后台调整模型或配置后会自动同步到你的工作空间。

> **安全提示**：你的专属订阅链接内含个人 API 凭证，请勿转发给他人。如不慎泄露，可在门户随时点击「重置订阅链接」一键吊销旧链接。
`),
		},
		{
			Slug:      "wechat-kiki-assistant",
			Title:     "手机微信绑定 Kiki 个人小助理（3 步）",
			Published: true,
			Pinned:    false,
			Order:     20,
			Markdown: strings.TrimSpace(`
## 3 步把 Kiki 接入个人微信

1. **导入课题组订阅包**：订阅包已内置 ` + "`Kiki`" + ` 个人小助理角色（支持记忆同步与手机端精简排版）。
2. **在 Kiki 中扫码登录微信通道**：进入「设置 → 通信信道（IM）」新增 WeChat 通道并扫码登录。登录态仅存放在你本机 Kiki Home，不会上传至课题组网关。
3. **绑定默认角色为 Kiki**：在微信通道会话设置中将默认角色选为 **Kiki**，之后在微信发消息即可查文献、记实验待办与快速问答。
`),
		},
	}
}

func validSeriesStatusOverride(status string) bool {
	switch strings.TrimSpace(strings.ToLower(status)) {
	case "", "auto", "abundant", "healthy", "limited", "maintenance", "unavailable":
		return true
	default:
		return false
	}
}

func validSafeLinkURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http"
}

func ValidatePortalSettings(settings objects.PortalSettings) error {
	if len(settings.Announcements) > 100 || len(settings.Guides) > 100 {
		return fmt.Errorf("at most 100 announcements and 100 guides")
	}
	slugs := map[string]bool{}
	for _, set := range [][]*objects.PortalDocument{settings.Announcements, settings.Guides} {
		for _, doc := range set {
			if doc == nil || !portalSlug.MatchString(doc.Slug) || slugs[doc.Slug] {
				return fmt.Errorf("each document requires a unique lowercase slug")
			}
			slugs[doc.Slug] = true
			if len(doc.Title) == 0 || len(doc.Title) > 200 || len(doc.Markdown) > 128*1024 {
				return fmt.Errorf("document title or Markdown exceeds limits")
			}
		}
	}
	if len(settings.ModelSeries) > 100 {
		return fmt.Errorf("at most 100 model series rules")
	}
	seriesSlugs := map[string]bool{}
	for _, rule := range settings.ModelSeries {
		if rule == nil || !portalSlug.MatchString(rule.Slug) || seriesSlugs[rule.Slug] {
			return fmt.Errorf("each model series requires a unique lowercase slug")
		}
		seriesSlugs[rule.Slug] = true
		if strings.TrimSpace(rule.Title) == "" || len(rule.Title) > 120 {
			return fmt.Errorf("model series %q requires a title (1-120 chars)", rule.Slug)
		}
		if len(rule.Subtitle) > 200 || len(rule.Badge) > 64 || len(rule.WhenToUse) > 500 || len(rule.ExpectedQuota) > 500 {
			return fmt.Errorf("model series %q text field exceeds limits", rule.Slug)
		}
		if len(rule.ModelPatterns) > 50 {
			return fmt.Errorf("model series %q has too many model patterns", rule.Slug)
		}
		for _, pat := range rule.ModelPatterns {
			if strings.TrimSpace(pat) == "" || len(pat) > 128 {
				return fmt.Errorf("model series %q has invalid model pattern", rule.Slug)
			}
		}
		if !validSeriesStatusOverride(rule.StatusOverride) {
			return fmt.Errorf("model series %q has invalid status override %q", rule.Slug, rule.StatusOverride)
		}
	}
	if settings.Onboarding != nil {
		ob := settings.Onboarding
		if len(ob.HeroTitle) > 200 || len(ob.HeroSubtitle) > 500 || len(ob.SkillsHint) > 500 {
			return fmt.Errorf("onboarding text exceeds limits")
		}
		if len(ob.Downloads) > 20 {
			return fmt.Errorf("at most 20 download links")
		}
		for _, d := range ob.Downloads {
			if d == nil || strings.TrimSpace(d.Platform) == "" || len(d.Platform) > 64 || strings.TrimSpace(d.Label) == "" || len(d.Label) > 120 || len(d.Note) > 200 || !validSafeLinkURL(d.URL) {
				return fmt.Errorf("invalid onboarding download link")
			}
		}
		for _, steps := range [][]*objects.PortalOnboardingStep{ob.QuickstartSteps, ob.WechatSteps} {
			if len(steps) > 20 {
				return fmt.Errorf("at most 20 onboarding steps per section")
			}
			for _, step := range steps {
				if step == nil || strings.TrimSpace(step.Title) == "" || len(step.Title) > 160 || len(step.Description) > 600 || len(step.Code) > 2048 {
					return fmt.Errorf("invalid onboarding step")
				}
			}
		}
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	if len(data) > 1024*1024 {
		return fmt.Errorf("portal content exceeds 1 MiB")
	}
	return nil
}

func normalizeOnboarding(ob *objects.PortalOnboardingSettings) *objects.PortalOnboardingSettings {
	if ob == nil {
		return DefaultPortalOnboarding()
	}
	out := *ob
	if out.Downloads == nil {
		out.Downloads = []*objects.PortalDownloadLink{}
	}
	if out.QuickstartSteps == nil {
		out.QuickstartSteps = []*objects.PortalOnboardingStep{}
	}
	if out.WechatSteps == nil {
		out.WechatSteps = []*objects.PortalOnboardingStep{}
	}
	return &out
}

func normalizeModelSeries(rules []*objects.PortalModelSeriesRule) []*objects.PortalModelSeriesRule {
	if rules == nil {
		return []*objects.PortalModelSeriesRule{}
	}
	out := make([]*objects.PortalModelSeriesRule, 0, len(rules))
	for _, r := range rules {
		if r == nil {
			continue
		}
		cp := *r
		cp.StatusOverride = strings.TrimSpace(strings.ToLower(cp.StatusOverride))
		if cp.ModelPatterns == nil {
			cp.ModelPatterns = []string{}
		}
		out = append(out, &cp)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].Slug < out[j].Slug
	})
	return out
}

func (s *SystemService) loadStoredPortalSettings(ctx context.Context) (*storedPortalSettings, bool, error) {
	row, err := s.entFromContext(ctx).System.Query().Where(system.KeyEQ(SystemKeyPortalSettings)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var stored storedPortalSettings
	if err := json.Unmarshal([]byte(row.Value), &stored); err != nil {
		return nil, false, err
	}
	return &stored, true, nil
}

func (s *SystemService) PortalSettings(ctx context.Context) (*objects.PortalSettings, error) {
	// Direct read gives publishing an immediate read-after-write contract.
	stored, exists, err := s.loadStoredPortalSettings(ctx)
	if err != nil {
		return nil, err
	}
	if !exists {
		return &objects.PortalSettings{
			Announcements:              []*objects.PortalDocument{},
			Guides:                     DefaultPortalGuides(),
			ModelSeries:                DefaultPortalModelSeries(),
			AutoIncludeUnmatchedModels: true,
			Onboarding:                 DefaultPortalOnboarding(),
		}, nil
	}
	settings := objects.PortalSettings{
		Announcements: stored.Announcements,
		Guides:        stored.Guides,
		ModelSeries:   stored.ModelSeries,
		Onboarding:    stored.Onboarding,
	}
	if settings.Announcements == nil {
		settings.Announcements = []*objects.PortalDocument{}
	}
	if settings.Guides == nil {
		settings.Guides = []*objects.PortalDocument{}
	}
	if !stored.ModelSeriesConfigured && len(settings.ModelSeries) == 0 {
		settings.ModelSeries = DefaultPortalModelSeries()
	} else {
		settings.ModelSeries = normalizeModelSeries(settings.ModelSeries)
	}
	if stored.AutoIncludeUnmatchedModels == nil {
		settings.AutoIncludeUnmatchedModels = true
	} else {
		settings.AutoIncludeUnmatchedModels = *stored.AutoIncludeUnmatchedModels
	}
	if !stored.OnboardingConfigured && settings.Onboarding == nil {
		settings.Onboarding = DefaultPortalOnboarding()
	} else {
		settings.Onboarding = normalizeOnboarding(settings.Onboarding)
	}
	if err := ValidatePortalSettings(settings); err != nil {
		return nil, err
	}
	return &settings, nil
}

func (s *SystemService) SetPortalSettings(ctx context.Context, input objects.PortalSettingsInput) (*objects.PortalSettings, error) {
	existing, exists, err := s.loadStoredPortalSettings(ctx)
	if err != nil {
		return nil, err
	}

	stored := storedPortalSettings{
		Announcements: input.Announcements,
		Guides:        input.Guides,
	}
	if stored.Announcements == nil {
		stored.Announcements = []*objects.PortalDocument{}
	}
	if stored.Guides == nil {
		stored.Guides = []*objects.PortalDocument{}
	}

	if input.ModelSeries != nil {
		stored.ModelSeries = normalizeModelSeries(input.ModelSeries)
		stored.ModelSeriesConfigured = true
	} else if exists {
		stored.ModelSeries = existing.ModelSeries
		stored.ModelSeriesConfigured = existing.ModelSeriesConfigured
	} else {
		stored.ModelSeries = DefaultPortalModelSeries()
		stored.ModelSeriesConfigured = false
	}

	if input.AutoIncludeUnmatchedModels != nil {
		v := *input.AutoIncludeUnmatchedModels
		stored.AutoIncludeUnmatchedModels = &v
	} else if exists && existing.AutoIncludeUnmatchedModels != nil {
		v := *existing.AutoIncludeUnmatchedModels
		stored.AutoIncludeUnmatchedModels = &v
	} else {
		v := true
		stored.AutoIncludeUnmatchedModels = &v
	}

	if input.Onboarding != nil {
		stored.Onboarding = normalizeOnboarding(input.Onboarding)
		stored.OnboardingConfigured = true
	} else if exists {
		stored.Onboarding = existing.Onboarding
		stored.OnboardingConfigured = existing.OnboardingConfigured
	} else {
		stored.Onboarding = DefaultPortalOnboarding()
		stored.OnboardingConfigured = false
	}

	effective := objects.PortalSettings{
		Announcements:              stored.Announcements,
		Guides:                     stored.Guides,
		ModelSeries:                stored.ModelSeries,
		AutoIncludeUnmatchedModels: *stored.AutoIncludeUnmatchedModels,
		Onboarding:                 normalizeOnboarding(stored.Onboarding),
	}
	if !stored.ModelSeriesConfigured && len(effective.ModelSeries) == 0 {
		effective.ModelSeries = DefaultPortalModelSeries()
	}
	if err := ValidatePortalSettings(effective); err != nil {
		return nil, err
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	if err := s.setSystemValue(ctx, SystemKeyPortalSettings, string(data)); err != nil {
		return nil, err
	}
	return &effective, nil
}

func (s *PortalService) Content(ctx context.Context) (*objects.PortalSettings, error) {
	if _, err := portalCurrentUser(ctx); err != nil {
		return nil, err
	}
	settings, err := s.system.PortalSettings(authz.WithSystemBypass(ctx, "portal-published-content"))
	if err != nil {
		return nil, err
	}
	publishedDocs := func(docs []*objects.PortalDocument) []*objects.PortalDocument {
		out := []*objects.PortalDocument{}
		for _, doc := range docs {
			if doc.Published {
				out = append(out, doc)
			}
		}
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Pinned != out[j].Pinned {
				return out[i].Pinned
			}
			return out[i].Order < out[j].Order
		})
		return out
	}
	publishedSeries := make([]*objects.PortalModelSeriesRule, 0, len(settings.ModelSeries))
	for _, rule := range settings.ModelSeries {
		if rule != nil && rule.Published {
			publishedSeries = append(publishedSeries, rule)
		}
	}
	settings.Announcements = publishedDocs(settings.Announcements)
	settings.Guides = publishedDocs(settings.Guides)
	settings.ModelSeries = publishedSeries
	return settings, nil
}

func (s *PortalService) CurrencyCode(ctx context.Context) (string, error) {
	if _, err := portalCurrentUser(ctx); err != nil {
		return "", err
	}
	settings, err := s.system.GeneralSettings(authz.WithSystemBypass(ctx, "portal-display-currency"))
	if err != nil {
		return "", err
	}
	return settings.CurrencyCode, nil
}
