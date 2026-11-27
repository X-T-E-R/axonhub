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
			ExpectedQuota: "长周定额，单号每周约 4–5.5B tokens（日常高频推荐优先用 GPT-6 Luna，攻坚再用 Sol）",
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
			Slug:          "codex-auto-review",
			Title:         "Codex Auto Review",
			Subtitle:      "OpenAI Codex 自动安全审批内置模型",
			Badge:         "内部专用",
			ModelPatterns: []string{"codex-auto-review", "codex-auto-review*", "axon/codex-auto-review"},
			WhenToUse:     "供 OpenAI Codex 开启 approvals_reviewer = \"auto_review\" 时自动调用，无需手动选择。",
			ExpectedQuota: "随 GPT 通道自动调度",
			Published:     false,
			Order:         55,
		},
		{
			Slug:          "swe-2",
			Title:         "SWE-2",
			Subtitle:      "高速代码库定位与多文件检索底座（Kiki 内部子代理专用）",
			Badge:         "内部专用",
			ModelPatterns: []string{"swe-2", "devin/swe-2"},
			WhenToUse:     "仅供 Kiki 内部 explore 子代理自动调用进行代码定位与快速检索，不在主对话模型列表中单独开放。",
			ExpectedQuota: "Kiki 内部子代理自动调度",
			Published:     false,
			Order:         58,
		},
		{
			Slug:          "swe-2-1",
			Title:         "SWE-2.1",
			Subtitle:      "编码与终端主力 · 支持其他 Harness · 限时至 2026-12-19",
			Badge:         "限时至 12-19",
			ModelPatterns: []string{"swe-2.1", "swe-2-1", "devin/swe-2.1", "devin/swe-2-1"},
			WhenToUse:     "来自独立 SWE 工程渠道，除 Kiki 外支持接入 Claude Code、DSH、OpenCode、Cline 等编程 Harness（严禁裸脚本跑批；限时提供至 2026-12-19）。",
			ExpectedQuota: "限时提供至 2026-12-19 · 共享工程池，按需用于编码与终端开发",
			Published:     true,
			Order:         60,
		},
		{
			Slug:          "cmd-ds",
			Title:         "DeepSeek V4.1 Flash",
			Subtitle:      "全端通用（Kiki / 其他 Harness / 开放 API）· 500k",
			Badge:         "开放 API",
			ModelPatterns: []string{"deepseek-v4.1-flash", "deepseek-v4-flash", "cmd/deepseek-v4.1-flash", "deepseek/deepseek-v4.1-flash", "deepseek-v4*"},
			WhenToUse:     "来自独立商业通道，三栖支持 Kiki、Claude Code / DSH / OpenCode 等编程 Harness，以及沉浸式翻译、Zotero 与 Python 轻量脚本。",
			ExpectedQuota: "共享商业 API 池每月约 5B tokens（翻译插件与轻量脚本请固定选它）",
			Published:     true,
			Order:         70,
		},
		{
			Slug:          "kimi",
			Title:         "Kimi K3.1 Pro",
			Subtitle:      "国产常规对话备选",
			Badge:         "备选补充",
			ModelPatterns: []string{"k3.1-pro", "k3*", "kimi*"},
			WhenToUse:     "普通中文日常问答与换口味备选，来自独立 Coding 渠道，支持 Kiki 与 Claude Code / Cline 等编程 Harness（复杂推理请选 Gemini 4 或 GPT-6.2）。",
			ExpectedQuota: "双周期滚动窗口实时刷新",
			Published:     true,
			Order:         80,
		},
		{
			Slug:          "opus",
			Title:         "Claude Opus 5.5",
			Subtitle:      "英文顶刊精修与复杂重构（AGY 强风控 · 仅限 Kiki）",
			Badge:         "余量较少",
			ModelPatterns: []string{"claude-opus-5-5", "claude-opus*"},
			WhenToUse:     "英文一区论文终稿润色、Rebuttal 精修或疑难架构点杀（来自 AGY 强风控渠道，仅限 Kiki 主对话可选，严禁接入 Claude Code / DSH）。",
			ExpectedQuota: "配额较少，请仅在英文一区终稿润色、Rebuttal 或疑难重构时点杀使用",
			Published:     true,
			Order:         90,
		},
	}
}

func DefaultPortalOnboarding() *objects.PortalOnboardingSettings {
	return &objects.PortalOnboardingSettings{
		HeroTitle:    "课题组 AI 统一接入与使用门户",
		HeroSubtitle: "校园网免代理直连组内共享旗舰模型池（Gemini 4 · GPT-6.2 · Claude Opus 5.5 · SWE-2.1），官方原生支持 Kiki 桌面端与 OpenAI Codex 两大客户端。",
		Downloads:    DefaultAutoSyncedDownloads(),
		QuickstartSteps: []*objects.PortalOnboardingStep{
			{
				Title:       "下载并打开 Kiki 客户端",
				Description: "按系统下载桌面版安装包并先打开一次（Windows 遇 SmartScreen 拦截点「更多信息 → 仍要运行」；macOS 按住 Control 点击选「打开」），默认走本站直连，无需访问 GitHub。",
			},
			{
				Title:       "一键导入你的专属课题组订阅",
				Description: "先安装并打开一次 Kiki 桌面端，再点「一键导入到 Kiki」自动绑定；若未唤起，可点右侧「复制订阅链接」到 Kiki「设置 → 订阅与配置」粘贴。",
			},
			{
				Title:       "开始使用并保持自动热更新",
				Description: "导入完成后，请在主界面选择你的论文或代码文件夹直接发消息开启普通工作会话（点击左上角 + 新建会话；内置『小助理』角色仅用于绑定手机微信随身联动）。默认启用 Gemini 4 Neon、kiki-office 与断连自动续跑插件，后台更新模型后会自动同步且保留个人偏好。",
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
				Title:       "在弹窗绑定「小助理」角色",
				Description: "Kiki 弹出「收到一条消息」卡片后，目标选「角色：小助理」并勾上「同时设为日常会话」，点击「绑定」即可随时在手机微信查文献、跑代码与收通知。",
			},
		},
		SkillsHint: "在按需技能架复制安装口令发给 Kiki 即可校验 SHA256 自动装入个人目录；云控多模态媒体生成（GPT Image 2.6 / 阿里云百炼作图、ElevenLabs / 百炼语音 TTS、三维模型）复用同一把个人密钥，调用前自动同步最新在线模型目录。",
	}
}

func DefaultPortalGuides() []*objects.PortalDocument {
	return []*objects.PortalDocument{
		{
			Slug:      "why-kiki-and-rules",
			Title:     "新手必读：Kiki、Codex 与其他 Harness 怎么选？为什么部分模型严禁外接",
			Published: true,
			Pinned:    true,
			Order:     10,
			Markdown: strings.TrimSpace(`
## 一张表看懂：四类接入方式与可用模型矩阵（可重叠）

课题组门户的模型来自不同上游渠道，**能否接入外部编程客户端（如 Claude Code、DSH、OpenCode）完全取决于该模型底层渠道的风控机制**：

| 接入方式 / 客户端 | 可用模型范围 | 底层渠道与风控说明 | 典型适用场景 |
| --- | --- | --- | --- |
| **Kiki 桌面端（推荐 · 全模型）** | **全部已授权模型**（独占 ` + "`gemini-4-*`" + `、` + "`claude-opus-5-5`" + `，并含 GPT / SWE / DeepSeek / Kimi） | 一键订阅自动配齐官方请求身份，免配密钥 | 论文精读、顶刊改稿、生图、三线表 Word/PPT、全栈开发与微信联动 |
| **OpenAI Codex（官方支持）** | ` + "`gpt-6.2-sol`" + `、` + "`gpt-6-luna`" + `（含自动审批 ` + "`codex-auto-review`" + `） | 原生 OpenAI ` + "`Responses`" + ` 协议池 | 习惯在 Codex 桌面端或 VS Code / Cursor 扩展中写代码 |
| **其他 Harness（Claude Code / DSH / OpenCode / Cline）** | **` + "`swe-2.1`" + `、` + "`deepseek-v4.1-flash`" + `、` + "`k3.1-pro`" + `** | 非 AGY 独立工程/商业渠道，网关原生兼容 Anthropic ` + "`/v1/messages`" + ` 与 OpenAI ` + "`/v1`" + ` | 习惯使用 Claude Code、DSH、OpenCode、Roo Code 等外部编程代理 |
| **标准开放 API（翻译插件 / 脚本）** | **唯一开放** ` + "`deepseek-v4.1-flash`" + ` | 纯商业无状态 API 通道，无客户端会话指纹限制 | Zotero 文献翻译、沉浸式网页翻译、Python 轻量脚本测试 |

---

## 能不能接入 Claude Code / DSH 等外部客户端？为什么有的行、有的完全不行？

不少同学会问：**“既然我有个人 ` + "`ah-`" + ` 密钥，能不能把 ` + "`claude-opus-5-5`" + ` 或 ` + "`gemini-4-neon`" + ` 填进 Claude Code 或 DSH 里用？”**

答案很明确：**看底层渠道——有的完全不行，有的可以直接用**：

1. **` + "`claude-opus-5-5`" + ` 与 ` + "`gemini-4-*`" + ` 来自 AGY（Antigravity）强风控渠道——完全不行（仅限 Kiki）**：AGY 上游会实时校验完整客户端指纹、系统头信息与会话行为序列，且网关侧已将 ` + "`claude-opus-5-5`" + ` 锁定仅放行 Kiki 请求身份。一旦把它们填进 Claude Code、DSH、Chatbox 或自写脚本，不仅请求会被拦截报错，还会触发上游异常风控导致**整池共享账号连坐封停**。
2. **` + "`swe-2.1`" + `、` + "`deepseek-v4.1-flash`" + ` 与 ` + "`k3.1-pro`" + ` 来自其他独立渠道——可以接入 Claude Code / DSH / OpenCode**：这三款模型分别运行在独立的 SWE 工程池、商业 API 通道与 Kimi Coding 通道上（AxonHub 网关已自动双向打通 Anthropic ` + "`/v1/messages`" + ` 与 OpenAI ` + "`/v1/chat/completions`" + `），没有 AGY 渠道的苛刻指纹限制，可在门户「模型与额度」页底部一键生成配置接入 Claude Code、DSH、OpenCode 或 Cline。
3. **` + "`gpt-6.2-sol`" + ` 与 ` + "`gpt-6-luna`" + ` 专供 Kiki 与 OpenAI Codex**：走原生 ` + "`Responses`" + ` 协议，支持 Kiki 与官方 OpenAI Codex 桌面端/插件，不用于 Claude Code / DSH。
4. **翻译插件与自写脚本唯一使用 ` + "`deepseek-v4.1-flash`" + `**：` + "`swe-2.1`" + ` 与 ` + "`k3.1-pro`" + ` 虽支持交互式编程 Harness，但仍属共享工程池，严禁写循环脚本裸跑数据；凡是接 Zotero、沉浸式翻译或写 Python 测试脚本，请固定填写 ` + "`deepseek-v4.1-flash`" + `。

---

## 共享号池三条硬性底线（请全组共同守护）

1. **严禁将 AGY 模型外接或裸脚本跑批共享池**：严禁把 ` + "`claude-opus-5-5`" + `、` + "`gemini-4-*`" + ` 填入任何外部客户端；严禁使用 Python / Node / ` + "`curl`" + ` 批量并发跑批除 ` + "`deepseek-v4.1-flash`" + ` 以外的任何模型。
2. **严禁用于软件逆向破解与违规载荷（零容忍）**：严禁在任何客户端或模型中发起软件破解、注册机/序列号绕过、商业 DRM 脱壳、漏洞利用或免杀木马等请求——此类请求会触发上游安全审计并直接封停整个课题组号池。
3. **凭证仅限本人使用**：请勿将个人订阅链接或 ` + "`ah-`" + ` 密钥外传或提交至公开 Git 仓库；如不慎泄露，请立即在门户首页点击「重置订阅链接」或在「我的 API Key」页面轮换密钥。
`),
		},
		{
			Slug:      "kiki-quickstart",
			Title:     "Kiki 桌面端 3 步安装与一键订阅指南",
			Published: true,
			Pinned:    true,
			Order:     20,
			Markdown: strings.TrimSpace(`
## 第 1 步：按系统下载并安装 Kiki 桌面端

前往门户首页「Kiki 桌面端」标签页下载对应系统安装包（主按钮默认走**本站镜像直连 · 免连 GitHub**，自动同步最新版，右侧亦保留 GitHub 原源备选）：

- **Windows（x64）**：点击 ` + "`Kiki 桌面版 (Windows x64)`" + ` 本站镜像按钮直接下载安装（免管理员权限）。首次安装若弹出 Windows SmartScreen 拦截提示，点击 **「更多信息 → 仍要运行」** 即可。课题组特制版已内置 Git Bash；若使用 GitHub 公开版，请同时安装首页提供的 **Git for Windows（国内镜像直连）** 以避免 ` + "`Bash`" + ` 工具报错。
- **macOS（Apple Silicon / Intel）**：M1–M4 芯片请下载 ` + "`Apple Silicon`" + ` 本站镜像版，旧款 Intel Mac 下载 ` + "`Intel`" + ` 版。macOS 首次启动若遇未公证提示，在「应用程序」中按住 Control 键点击 Kiki 选择「打开」确认即可。
- **Linux GPU 服务器（无界面）**：在门户首页操作系统栏切到「Linux GPU 服务器」，直接复制预填了你专属订阅地址的一行终端安装命令（脚本默认优先走本站镜像免连 GitHub）执行即可。

---

## 第 2 步：一键导入课题组专属订阅

1. **先安装并打开一次桌面端 Kiki**，再回到门户首页点击 **「一键导入到 Kiki」** 按钮，浏览器会直接唤起桌面端订阅弹窗。
2. 保持默认的 **自动同步更新** 模式点击确认，单条订阅即可自动配齐当前分组全部授权模型、学术检索通道（Exa + Tavily）、云控多模态媒体生成与官方 ` + "`kiki-office`" + ` 插件。
3. 若浏览器未弹出唤起提示，可点击门户上的「复制订阅链接」，打开 Kiki **设置 → 订阅与配置 → 添加订阅** 粘贴链接完成绑定。

---

## 第 3 步：开启普通工作会话、模型切换与自动热更新

- **开启普通工作会话**：导入完成后，请在主界面选择你的论文或代码文件夹直接发消息开启普通工作会话（点击左上角 ` + "`+`" + ` 新建会话；内置『小助理』角色仅用于绑定手机微信随身联动）。
- **按任务切换模型**：对话输入框下方可随时切换模型——日常全模态与论文精读默认用 ` + "`Gemini 4 Neon`" + `，开题立意与高审美表达用 ` + "`Gemini 4 Carbon`" + `，硬核算法与审稿挑刺用 ` + "`GPT-6.2 Sol`" + `，多文件代码修改用 ` + "`SWE-2.1`" + `，英文一区终稿润色可按需点杀 ` + "`Claude Opus 5.5`" + `。
- **无感热更新与自动续跑**：默认内置官方 ` + "`kiki-office`" + ` 与断连自动续跑插件（` + "`argon-error-recovery`" + `）；后台新增模型或更新路由后，Kiki 会在后台自动拉取同步，同时完整保留你在本地修改的主题、默认模型与个人技能。
- **查看余量与吊销泄露链接**：各模型实时状态与滚动窗口余量见门户「模型与额度」页；若不慎在截图中暴露了订阅地址，点击门户首页「重置订阅链接」即可秒级作废旧链接。

---

## 常见首次运行依赖排查（Bash 与 Office 文档插件）

1. **Windows 下 ` + "`Bash`" + ` 工具报错或提示找不到 bash**：优先使用首页默认的 **Windows 课题组特制版**（已内置 Git Bash）；若已安装 GitHub 公开版，请安装首页的 **Git for Windows（国内镜像直连）** 后重启 Kiki。
2. **读取或生成 Word / Excel / PPT 时 ` + "`kiki-office`" + ` / ` + "`office_view`" + ` 提示缺少 ` + "`officecli`" + `**：` + "`kiki-office`" + ` 需在本机安装固定版本前置组件 ` + "`officecli` (`v1.0.152`)" + `。打开 Kiki **设置 → 插件 → Kiki Office Suite** 点击安装前置依赖并确认下载；若校园网直连 GitHub 较慢导致下载超时，可临时开启代理完成一次下载，或直接告诉 Kiki 改用 Python（` + "`python-docx`" + ` / ` + "`openpyxl`" + ` / ` + "`python-pptx`" + `）读写文档。
`),
		},
		{
			Slug:      "codex-quickstart",
			Title:     "OpenAI Codex 桌面端与插件完整接入教程",
			Published: true,
			Pinned:    true,
			Order:     30,
			Markdown: strings.TrimSpace(`
## 适用场景与可用模型

如果你日常习惯在 **OpenAI Codex 桌面应用**（Windows / macOS 官方桌面端，含新版 ChatGPT 桌面应用内的 ` + "`Codex`" + ` 视图）或 **VS Code / Cursor 官方 Codex 扩展** 中写代码，无需安装 Kiki，即可通过网关接口 **` + "`https://api.zjuam.art/v1`" + `** 官方原生直连组内 GPT 旗舰号池：

- **` + "`gpt-6.2-sol`" + `**：深度严密推理主力（支持 ` + "`high`" + ` / ` + "`xhigh`" + ` 思考强度），适合复杂算法推导、棘手 Bug 根因定位与代码审查。
- **` + "`gpt-6-luna`" + `**：高速全能工程主力，适合高频日常编码、多文件重构与快速迭代。
- **` + "`codex-auto-review`" + `**：配置 ` + "`approvals_reviewer = \"auto_review\"`" + ` 后，Codex 会自动调用同通道已接通的 ` + "`codex-auto-review`" + ` 模型完成命令安全审批。

---

## 第 1 步：在桌面端或 IDE 插件中打开全局 ` + "`config.toml`" + `

1. 打开 **OpenAI Codex 桌面应用**（或新版 ChatGPT 桌面端切到 ` + "`Codex`" + ` 视图），亦可在 VS Code / Cursor 扩展商店安装官方 **OpenAI Codex** 扩展。
2. 点击界面右上角齿轮图标 **Settings（设置）→ Open config.toml**，直接用编辑器打开你的**用户全局配置文件**：
   - **Windows 全局路径**：` + "`%USERPROFILE%\\.codex\\config.toml`" + `（即 ` + "`C:\\Users\\你的用户名\\.codex\\config.toml`" + `）
   - **macOS / Linux 全局路径**：` + "`~/.codex/config.toml`" + `
3. **重要提醒**：必须写入上述**用户主目录全局 ` + "`config.toml`" + `**！新版 Codex 安全策略会直接忽略单个代码仓库项目文件夹下 ` + "`.codex/config.toml`" + ` 中的 ` + "`model_provider`" + ` 与 ` + "`model_providers`" + ` 配置。

> **无界面 Linux GPU 服务器补充**：仅在纯终端服务器环境下，才需通过 ` + "`npm install -g @openai/codex`" + ` 安装命令行版，同样编辑服务器上的 ` + "`~/.codex/config.toml`" + ` 即可。

---

## 第 2 步：一键复制并粘贴完整桌面端 ` + "`config.toml`" + `（免配环境变量）

桌面端图形应用在 Windows / macOS 上经常读不到终端 Shell 环境变量。推荐直接在**门户首页 →「OpenAI Codex」标签页第 2 步**点击 **「一键复制完整配置（含个人密钥）」**，将以下课题组实战验证的完整配置写入全局 ` + "`config.toml`" + ` 并保存（保存后新开一个会话即可生效）：

` + "```toml\nmodel = \"gpt-6.2-sol\" # 日常高频极速可改为 \"gpt-6-luna\"\nmodel_reasoning_effort = \"high\"\nmodel_context_window = 600000\nmodel_auto_compact_token_limit = 400000\napprovals_reviewer = \"auto_review\"\nmodel_provider = \"zju_lab\"\n\n[agents]\nmax_concurrent_threads_per_session = 15\ndefault_subagent_reasoning_effort = \"medium\"\n\n[model_providers.zju_lab]\nname = \"ZJU Lab Gateway\"\nbase_url = \"https://api.zjuam.art/v1\"\nmodel_catalog_url = \"https://api.zjuam.art/v1/models\"\nwire_api = \"responses\"\nexperimental_bearer_token = \"替换为你的ah-个人密钥\"\nsupports_websockets = false\nstream_idle_timeout_ms = 300000\n```" + `

- **配置亮点说明**：
  - ` + "`experimental_bearer_token`" + ` 直接填入你的个人 ` + "`ah-`" + ` 密钥，彻底省去桌面应用读不到环境变量的烦恼（注意保护本机配置文件权限，切勿提交到公开 Git 仓库）。
  - ` + "`model_context_window = 600000`" + ` 与 ` + "`model_auto_compact_token_limit = 400000`" + ` 对齐组内 ` + "`600k`" + ` 上下文与自动压缩水位；` + "`[agents]`" + ` 开启最高 15 并发子代理协同；` + "`supports_websockets = false`" + ` 与 ` + "`stream_idle_timeout_ms = 300000`" + ` 保障长推理流稳定不断连。
  - ` + "`name`" + ` 请保持 ` + "`\"ZJU Lab Gateway\"`" + `，**切勿写成 ` + "`\"OpenAI\"`**" + `，否则会触发官方内置账号登录拦截。

### 可选：改用环境变量模式（适合同步 Git Dotfiles 或多人共机服务器）

如果你需要将 ` + "`config.toml`" + ` 纳入版本管理而不希望在文件里明文保存密钥，可将 ` + "`[model_providers.zju_lab]`" + ` 中的 ` + "`experimental_bearer_token`" + ` 行替换为：

` + "```toml\nenv_key = \"ZJU_LAB_API_KEY\"\n```" + `

随后在系统中设置 ` + "`ZJU_LAB_API_KEY`" + ` 环境变量（Windows PowerShell 执行 ` + "`[Environment]::SetEnvironmentVariable(\"ZJU_LAB_API_KEY\", \"你的ah-密钥\", \"User\")`" + ` 后重启应用；macOS / Linux 将 ` + "`export ZJU_LAB_API_KEY=\"你的ah-密钥\"`" + ` 写入 ` + "`~/.zshrc`" + ` 或 ` + "`~/.bashrc`" + `）。

---

## 第 3 步（推荐）：安装课题组开源 ` + "`GPT with Taste`" + ` 行为提示词配方

Kiki 客户端已默认内置同款工程与审美提示词配方；在 Codex 桌面端安装该公开 MIT 配方（[https://github.com/NB-Corp/gpt-with-taste](https://github.com/NB-Corp/gpt-with-taste)）后，可让 GPT 摆脱机械反问与空洞套话，获得果断拍板、代码整洁与高审美的同款体验。

门户已内置免连 GitHub 的离线镜像包，直接按你的操作系统执行对应命令即可：

- **Windows PowerShell（免连 GitHub 本站镜像）**：

` + "```powershell\n$u = \"https://kiki.zjuam.art/api/codex/gpt-with-taste.tgz\"\ncurl.exe -fsSL $u -o taste.tgz; tar.exe -xzf taste.tgz\ncd gpt-with-taste; node scripts/install.mjs --hooks\n```" + `

- **macOS / Linux 终端（免连 GitHub 本站镜像）**：

` + "```bash\nu=\"https://kiki.zjuam.art/api/codex/gpt-with-taste.tgz\"\ncurl -fsSL \"$u\" | tar -xz && cd gpt-with-taste\nnode scripts/install.mjs --hooks\n```" + `

- **备选方式（网络可直连 GitHub 时）**：

` + "```bash\ngit clone https://github.com/NB-Corp/gpt-with-taste.git\ncd gpt-with-taste && node scripts/install.mjs --hooks\n```" + `

执行完成后，在 Codex 桌面端打开 **Settings → Hooks** 信任启用已安装的 Hook，随后**新开一个会话**即可生效。

---

## 常见问题排查（2026 最新版避坑）

1. **启动报错提示废弃字段**：请勿从旧版网帖复制已废弃的 ` + "`approval_policy = \"untrusted\"`" + ` 或 ` + "`wire_api = \"chat\"`" + `，新版 Codex 会直接报错拒绝启动；安全自动审批请使用上方的 ` + "`approvals_reviewer = \"auto_review\"`" + `，协议固定为 ` + "`wire_api = \"responses\"`" + `。
2. **配置写了但 Codex 仍提示登录官方账号**：请检查是否误把 ` + "`config.toml`" + ` 放进了当前项目目录的 ` + "`.codex/`" + ` 下——必须通过右上角 **Settings → Open config.toml** 写入用户主目录全局配置，且确保顶层 ` + "`model_provider = \"zju_lab\"`" + ` 位于所有 ` + "`[表头]`" + ` 之前。
3. **能否在 Codex 里把 ` + "`model`" + ` 改成 ` + "`gemini-4-neon`" + ` 或 ` + "`claude-opus-5-5`" + `？**：不能。Gemini、Claude Opus 与 SWE 并非 OpenAI ` + "`Responses`" + ` 协议，且共享号池在网关侧强制校验 Kiki 客户端身份；使用这些模型请直接打开 Kiki 桌面端。
`),
		},
		{
			Slug:      "translation-and-api",
			Title:     "其他 Harness（Claude Code / DSH / OpenCode）与翻译插件 / API 接入指南",
			Published: true,
			Pinned:    false,
			Order:     40,
			Markdown: strings.TrimSpace(`
## 一、接入其他编程 Harness（Claude Code / DSH / OpenCode / Cline）

由于 ` + "`swe-2.1`" + `、` + "`deepseek-v4.1-flash`" + ` 与 ` + "`k3.1-pro`" + ` 来自非 AGY 的独立渠道，网关已同时开放 **Anthropic Messages 接口（` + "`https://api.zjuam.art`" + `）** 与 **OpenAI 兼容接口（` + "`https://api.zjuam.art/v1`" + `）**，可直接接入外部编程代理：

| 模型 ID | 推荐度与定位 | 支持的外部 Harness | 是否允许裸脚本 API |
| --- | --- | --- | --- |
| ` + "`swe-2.1`" + ` | **主力推荐**（代码定位、多文件补丁与重构，限时至 12-19） | Claude Code、DSH、OpenCode、Cline、Roo Code | 否（仅限交互式 Harness） |
| ` + "`deepseek-v4.1-flash`" + ` | **高速通用**（全天稳定、响应极快） | Claude Code、DSH、OpenCode、Cline、Aider | **是（支持翻译与脚本）** |
| ` + "`k3.1-pro`" + ` | 备选补充（常规中文交互） | Claude Code、Cline、Roo Code | 否（仅限交互式 Harness） |

> **严禁混填提醒**：切勿将 ` + "`claude-opus-5-5`" + ` 或 ` + "`gemini-4-*`" + ` 填入下方配置！它们来自 AGY 强风控渠道，外接会直接报错并危及整池账号安全。你也可在门户「模型与额度」页底部一键复制自动填入真实密钥的命令。

### 1. Claude Code 与 DSH（Anthropic Messages 协议）

如果你的电脑原本登录过 Claude 官方账号，推荐使用**独立终端环境变量启动**，不会覆盖本机原有的官方登录态：

- **macOS / Linux 终端启动 Claude Code**：

` + "```bash\nexport ANTHROPIC_BASE_URL=\"https://api.zjuam.art\"\nexport ANTHROPIC_AUTH_TOKEN=\"替换为你的ah-个人密钥\"\nexport ANTHROPIC_MODEL=\"swe-2.1\"\nclaude\n```" + `

- **Windows PowerShell 启动 Claude Code**：

` + "```powershell\n$env:ANTHROPIC_BASE_URL = \"https://api.zjuam.art\"\n$env:ANTHROPIC_AUTH_TOKEN = \"替换为你的ah-个人密钥\"\n$env:ANTHROPIC_MODEL = \"swe-2.1\"\nclaude\n```" + `

- **持久化写入 ` + "`~/.claude/settings.json`" + `（适合专机使用）**：

` + "```json\n{\n  \"env\": {\n    \"ANTHROPIC_BASE_URL\": \"https://api.zjuam.art\",\n    \"ANTHROPIC_AUTH_TOKEN\": \"替换为你的ah-个人密钥\",\n    \"ANTHROPIC_MODEL\": \"swe-2.1\"\n  }\n}\n```" + `

- **DSH / Cline（Anthropic Compatible 模式）**：协议选 ` + "`Anthropic Compatible`" + `，Base URL 填 ` + "`https://api.zjuam.art`" + `（无需加 ` + "`/v1`" + `），API Key 填门户个人密钥，Model 填 ` + "`swe-2.1`" + ` 或 ` + "`deepseek-v4.1-flash`" + `。

### 2. OpenCode / Cline / Roo Code（OpenAI 兼容接口）

若客户端使用 OpenAI 兼容协议，按以下三项填写即可：

- **Base URL**：` + "`https://api.zjuam.art/v1`" + `
- **API Key**：` + "`ah-开头的门户个人密钥`" + `
- **Model ID**：` + "`swe-2.1`" + ` 或 ` + "`deepseek-v4.1-flash`" + `

---

## 二、Zotero / 沉浸式翻译与 Python 轻量脚本（仅限 ` + "`deepseek-v4.1-flash`" + `）

所有模型中，**` + "`deepseek-v4.1-flash`" + ` 是唯一运行在纯商业无状态 API 通道上的开放模型**。配置网页翻译、文献插件或测试脚本时，请固定使用以下参数：

| 参数项 | 填写内容 | 备注说明 |
| --- | --- | --- |
| 接口基础地址（Base URL） | ` + "`https://api.zjuam.art/v1`" + ` | 若插件要求填完整对话端点，请填 ` + "`https://api.zjuam.art/v1/chat/completions`" + ` |
| API Key | ` + "`ah-开头的门户个人密钥`" + ` | 在门户左侧「我的 API Key」页点击复制按钮获取 |
| 模型名称（Model） | ` + "`deepseek-v4.1-flash`" + ` | 唯一开放外部翻译插件与脚本调用的高速模型 |

### 1. 沉浸式翻译与 Zotero PDF Translate

- **沉浸式翻译**：进入扩展 **设置 → 翻译服务 → OpenAI（或自定义兼容服务）**，接口地址填 ` + "`https://api.zjuam.art/v1/chat/completions`" + `，填入个人 ` + "`API Key`" + `，自定义模型填 ` + "`deepseek-v4.1-flash`" + `。
- **Zotero PDF Translate**：打开 Zotero **编辑 → 设置 → 翻译 → 服务**，选 ` + "`OpenAI`" + `，接口地址填 ` + "`https://api.zjuam.art/v1/chat/completions`" + `，模型改为 ` + "`deepseek-v4.1-flash`" + `（温度建议 ` + "`0.2`" + `）。

### 2. Python 轻量脚本调用示例

安装官方 SDK（` + "`pip install openai`" + `）后可按如下最小示例调用：

` + "```python\nfrom openai import OpenAI\n\nclient = OpenAI(\n    api_key=\"替换为你的ah-个人密钥\",\n    base_url=\"https://api.zjuam.art/v1\",\n)\n\nresponse = client.chat.completions.create(\n    model=\"deepseek-v4.1-flash\",\n    messages=[\n        {\"role\": \"user\", \"content\": \"请将以下英文摘要译为流畅的中文学术表述：...\"}\n    ],\n)\nprint(response.choices[0].message.content)\n```" + `
`),
		},
		{
			Slug:      "skills-and-wechat",
			Title:     "进阶效率：17 款科研技能按需安装与手机微信小助理",
			Published: true,
			Pinned:    false,
			Order:     50,
			Markdown: strings.TrimSpace(`
## 一、按需安装 17 款课题组精选科研与创作技能

为了让 Kiki 基础订阅保持干净轻量，进阶垂直技能采用**按需自装**机制：

1. 打开门户左侧 **「按需技能架」**，可按分类筛选或直接搜索需要的能力。
2. 点击单个技能右侧的 **「复制 AI 自装口令」**（或勾选多项后点击批量复制），直接粘贴发送给 Kiki 对话窗口。
3. Kiki 会自动从课题组门户下载对应技能包、逐一核对 ` + "`SHA256`" + ` 完整性校验值，并解压安装到你的个人 ` + "`skills/`" + ` 目录，全程无需手动解压搬运。

### 课题组高频必装技能推荐

- **AIGC 检出率与去 AI 痕双轨审计（` + "`aigc-detector`" + `）**：离线零消耗扫描中英文论文中的高频 AI 句法特征，定位重点段落辅助人工精修。
- **人类级论文写作与顶刊润色（` + "`nb-writing`" + `）**：覆盖中英文学术论文起草、英文一区（Q1）摘要与正文改稿润色及工程文档撰写。
- **SCI 文献与专利检索（` + "`paper-search`" + `）**：打通学术数据库、Web of Science 与引文网络拓展，自动复用门户同一把个人密钥。
- **出版级学术文档与组会演示（` + "`office-craft`" + ` · ` + "`pptx`" + `）**：生成标准三线表 ` + "`.docx`" + `、带公式校验的实验看板 ` + "`.xlsx`" + ` 与结构化组会汇报 ` + "`.pptx`" + `。
- **参数化机械 CAD 与专利附图（` + "`parametric-cad`" + `）**：建模可水密打印的三维零件网格并导出 600 DPI 中文专利黑白消隐工程图。

---

## 二、3 步把 Kiki 小助理接入个人手机微信

绑定后，外出不在工位时也能直接用手机微信私聊自己电脑上的 Kiki 查文献、看实验进度或下发跑代码任务：

1. **添加微信渠道并扫码**：打开电脑端 Kiki **设置 → 通知与消息 → 通道与账号**，点击 **添加渠道 → 微信 → 能和 Kiki 对话**，用手机微信扫码确认（微信登录凭证仅保存在你自己的电脑本地，不经过门户服务器）。
2. **开启监听并发消息触发**：在微信渠道列表中打开 **监听** 开关，用手机给该微信发送任意一条消息（例如“你好”）。
3. **绑定日常会话角色**：电脑端 Kiki 弹出 **收到一条消息** 卡片后，目标选择 **角色：` + "`小助理`" + `**，勾选 **同时设为日常会话**，点击 **绑定** 即可完成。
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
