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
			Title:         "SWE-2",
			Subtitle:      "多文件代码库定位与快速修补",
			Badge:         "工程专精",
			ModelPatterns: []string{"swe-2", "devin/swe-2"},
			WhenToUse:     "多文件代码库定位、补丁编写、重构与端到端单测修复。",
			ExpectedQuota: "共享工程池，按需用于代码定位与补丁编写",
			Published:     true,
			Order:         60,
		},
		{
			Slug:          "cmd-ds",
			Title:         "DeepSeek V4.1 Flash",
			Subtitle:      "高速中文与轻量推理 · 500k",
			Badge:         "高速中文",
			ModelPatterns: []string{"deepseek-v4.1-flash", "deepseek-v4-flash", "cmd/deepseek-v4.1-flash", "deepseek/deepseek-v4.1-flash", "deepseek-v4*"},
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
			Subtitle:      "英文顶刊精修与复杂重构（仅主对话可选）",
			Badge:         "余量较少",
			ModelPatterns: []string{"claude-opus-5-5", "claude-opus*"},
			WhenToUse:     "英文一区论文终稿润色、Rebuttal 精修或疑难架构点杀（仅主控主对话可选，子代理不默认消耗）。",
			ExpectedQuota: "配额较少，请仅在英文一区终稿润色、Rebuttal 或疑难重构时点杀使用",
			Published:     true,
			Order:         90,
		},
	}
}

func DefaultPortalOnboarding() *objects.PortalOnboardingSettings {
	return &objects.PortalOnboardingSettings{
		HeroTitle:    "课题组 Kiki 统一接入与使用手册",
		HeroSubtitle: "一条专属订阅链接自动配齐全部模型、学术检索、云控多模态媒体（生图 / TTS / 3D）、Office 套件与每日热更新，校园网直连免代理。",
		Downloads: DefaultAutoSyncedDownloads(),
		QuickstartSteps: []*objects.PortalOnboardingStep{
			{
				Title:       "安装并打开 Kiki 客户端",
				Description: "下载对应系统桌面版完成安装（Windows 需装有 Git for Windows），无需手动填写任何 API 地址或搜索密钥。",
			},
			{
				Title:       "一键导入你的专属课题组订阅",
				Description: "点击上方「一键导入到 Kiki」直接唤起桌面端订阅弹窗（可按需勾选部分模块，或选择仅一次性导入），也可在 Kiki「设置 → 订阅与配置」粘贴订阅链接。",
			},
			{
				Title:       "开始使用并保持自动同步",
				Description: "订阅默认选用 Gemini 4 Neon 主力模型并开启官方 Kiki Office 插件，后台调整模型或配置后会自动热更新且保留你的个人偏好。",
			},
		},
		WechatSteps: []*objects.PortalOnboardingStep{
			{
				Title:       "添加微信对话渠道并扫码",
				Description: "打开 Kiki 桌面版「设置 → 通知与消息 → 通道与账号」，点击「添加渠道 → 微信 → 能和 Kiki 对话」，用手机微信扫码登录（登录态仅保存在你本机）。",
			},
			{
				Title:       "开启监听并发一条消息唤醒",
				Description: "在微信渠道行打开「监听」开关，用你想对话的微信号给它发任意一条消息（如“你好”）。",
			},
			{
				Title:       "在弹窗绑定 Kiki 小助理角色",
				Description: "Kiki 弹出「收到一条消息」卡片后，目标选「角色：Kiki」并勾上「同时设为日常会话」，点击「绑定」即可随时在手机微信查文献、跑代码与收通知。",
			},
		},
		SkillsHint: "无需手动解压搬运，在技能架复制安装口令直接发给 Kiki 即可校验 SHA256 自动装入个人目录；云控多模态媒体生成（CPR GPT Image 2.6 / 阿里云百炼作图、ElevenLabs / 百炼语音 TTS、Tripo 三维模型）复用同一把网关密钥，调用前自动拉取最新在线模型目录。",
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

1. **安装 Kiki 客户端**：在门户首页下载对应系统安装包并启动（Windows 需安装 Git for Windows；macOS 若遇拦截执行 ` + "`xattr -dr com.apple.quarantine /Applications/Kiki.app`" + `）。
2. **导入专属动态订阅**：在门户点击「一键唤起 Kiki」或执行复制的订阅命令，单把网关密钥自动激活全部授权模型、原生双路学术搜索（Exa + Tavily）、云控多模态媒体通道与官方 ` + "`kiki-office`" + ` 插件。
3. **自动同步与云控媒体热更**：Kiki 通过 ` + "`ETag`" + ` 自动同步后台模型与配置更新（保留你本地修改的默认模型与字号）；需要生图（CPR GPT Image 2.6 / 阿里云百炼）、语音合成（ElevenLabs / 百炼 TTS）或三维 ` + "`.glb`" + ` 模型生成时，安装对应云控媒体插件/技能即可在调用前实时发现最新在线模型。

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
## 3 步把 Kiki 小助理接入个人微信

1. **添加微信渠道并扫码**：打开 Kiki 桌面版 **设置 → 通知与消息 → 通道与账号**，点击 **添加渠道 → 微信 → 能和 Kiki 对话**，用手机微信直接扫码登录（登录凭据仅保存在你本机）。
2. **开启监听并发消息触发**：在微信渠道行打开 **监听** 开关，用微信号给它发送任意一条消息（例如“你好”）。
3. **绑定内置 Kiki 角色**：Kiki 弹出 **收到一条消息** 卡片后，目标选择 **角色：` + "`Kiki`" + `**（勾选 **同时设为日常会话**），点击 **绑定**。之后出门在外手机微信私聊即可查文献、让电脑跑代码或回复数字审批问题。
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
