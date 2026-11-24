import type { KikiLatestRelease, PortalDownloadLink, PortalQuotaWindow, PortalSeriesQuota, PortalSkillItem } from './data';
import type { ChannelQuotaWindow } from '@/features/channels/data/schema';

export interface ResolvedPortalDownload extends PortalDownloadLink {
  isPrimary: boolean;
}

export type PortalOSTarget = 'windows' | 'macos' | 'linux';
export type ModelCapabilityTag = 'daily' | 'multimodal' | 'reasoning' | 'coding' | 'long_context' | 'fast';
export type ModelGroupMode = 'tier' | 'family' | 'flat';
export type ModelSeriesGroupKey =
  | 'flagship_daily'
  | 'reasoning_coding'
  | 'editorial_long'
  | 'auto_discovered'
  | 'google'
  | 'openai'
  | 'anthropic'
  | 'open_coding'
  | 'other'
  | 'all';

export interface GroupedModelSeries {
  key: ModelSeriesGroupKey;
  labelKey: string;
  items: PortalSeriesQuota[];
}

export const DEFAULT_PORTAL_WEB_ORIGIN = 'https://kiki.zjuam.art';
export const DEFAULT_GATEWAY_DATA_ORIGIN = 'https://api.zjuam.art';
export const DEFAULT_KIKI_SUBSCRIPTION_NAME = '浙大课题组网关底座';

export type KikiSubscribeMode = 'auto' | 'manual' | 'once';

/**
 * Builds the official Kiki desktop deep-link URL for GUI subscription import:
 * `kiki://subscribe?url=<encoded>&name=<encoded>&mode=<auto|manual|once>`.
 */
export function buildKikiSubscribeSchemeURL(
  subscriptionURL: string,
  mode: KikiSubscribeMode = 'auto',
  name: string = DEFAULT_KIKI_SUBSCRIPTION_NAME
): string {
  if (!subscriptionURL) return '';
  return `kiki://subscribe?url=${encodeURIComponent(subscriptionURL)}&name=${encodeURIComponent(name)}&mode=${encodeURIComponent(mode)}`;
}

/**
 * Resolves the gateway API data-plane origin for direct `/v1/*` and `/raw/*` examples.
 * When accessed via the dedicated portal web host (`kiki.zjuam.art`), direct API calls
 * must target the gateway data-plane host (`api.zjuam.art`). Single-origin or local
 * deployments keep their current origin.
 */
export function resolveGatewayDataOrigin(windowOrigin: string): string {
  try {
    const parsed = new URL(windowOrigin);
    if (parsed.hostname.toLowerCase() === 'kiki.zjuam.art') {
      return DEFAULT_GATEWAY_DATA_ORIGIN;
    }
  } catch {
    // Fall through to raw origin
  }
  return windowOrigin || DEFAULT_GATEWAY_DATA_ORIGIN;
}

/**
 * Masks the 64-hex token segment inside a subscription URL while keeping the
 * origin and trailing 8 hex characters recognizable for quick verification.
 */
export function maskSubscriptionURL(raw: string): string {
  if (!raw) return '';
  return raw.replace(/(\/api\/sub\/)([a-f0-9]{12,})(\.tgz)/i, (_, prefix: string, token: string, ext: string) => {
    const tail = token.slice(-8);
    return `${prefix}••••••••${tail}${ext}`;
  });
}

/**
 * Returns true when an admin-configured command snippet references a dynamic
 * subscription placeholder or `/api/sub/` URL and therefore requires an active
 * personal subscription URL before being displayed or copied.
 */
export function isSubscriptionDependentCommand(template: string): boolean {
  if (!template) return false;
  return /\/api\/sub\/|<sub_url>|<subscription_url>/i.test(template);
}

/**
 * Interpolates a user's live subscription URL into admin-configured command templates
 * containing placeholder tokens like `<your_sub_token>.tgz` or `<sub_url>`.
 */
export function interpolateSubscriptionCommand(template: string, subscriptionURL: string): string {
  if (!template) return '';
  if (!subscriptionURL) return '';
  return template
    .replace(/https?:\/\/[^\s"']*\/api\/sub\/<[^>]+>\.tgz/gi, subscriptionURL)
    .replace(/<sub_url>/gi, subscriptionURL)
    .replace(/<subscription_url>/gi, subscriptionURL);
}

/**
 * Builds an OS-specific install/subscribe command with the user's real subscription URL.
 * Desktop platforms (`windows`, `macos`) use the native Kiki GUI import flow rather than
 * terminal commands, so only headless `linux` returns a CLI install/apply command.
 */
export function buildOSInstallCommand(os: PortalOSTarget, subscriptionURL: string, _cliCommand = ''): string {
  if (!subscriptionURL || os !== 'linux') return '';
  return `curl -fsSL ${DEFAULT_PORTAL_WEB_ORIGIN}/install.sh | bash -s -- --apply "${subscriptionURL}"`;
}

/**
 * Strictly matches normalized `platform` tokens (`windows` / `macos` / `linux`),
 * never display labels, so values like `darwin-arm64` never collide with `win`
 * and `"Kiki CLI for Windows"` never collides with `linux`.
 */
export function filterDownloadsByOS(downloads: PortalDownloadLink[], os: PortalOSTarget): PortalDownloadLink[] {
  if (!downloads.length) return [];
  const platformMatchers: Record<PortalOSTarget, RegExp> = {
    windows: /^(win|win32|win64|windows)([-_ ].*)?$/i,
    macos: /^(mac|macos|darwin|osx)([-_ ].*)?$/i,
    linux: /^(linux|ubuntu|debian|centos|fedora|rhel|arch|gpu|server)([-_ ].*)?$/i,
  };
  return downloads.filter((d) => platformMatchers[os].test(d.platform.trim()));
}

export const DEFAULT_KIKI_RELEASES_URL = 'https://github.com/X-T-E-R/kiki/releases';

/**
 * Resolves the downloadable installers for the selected OS tab.
 * Always guarantees GitHub-synced `/api/kiki/download/*` installers are present
 * even if admin `onboarding.downloads` is empty, while preserving custom admin
 * mirrors or helper links (e.g. Git for Windows) with clear primary/secondary priority.
 */
export function resolveOSDownloads(
  configuredDownloads: PortalDownloadLink[],
  os: PortalOSTarget,
  latestRelease?: KikiLatestRelease | null
): ResolvedPortalDownload[] {
  const matched = filterDownloadsByOS(configuredDownloads, os);
  const versionTag = latestRelease?.version || latestRelease?.tag || '';

  const fallbackByOS: Record<PortalOSTarget, ResolvedPortalDownload[]> = {
    windows: [
      {
        platform: 'windows',
        label: 'Kiki Desktop (Windows x64)',
        url: '/api/kiki/download/windows-x64',
        note: versionTag || 'GitHub 最新版',
        isPrimary: true,
      },
    ],
    macos: [
      {
        platform: 'macos',
        label: 'Kiki Desktop (macOS Apple Silicon)',
        url: '/api/kiki/download/macos-arm64',
        note: versionTag ? `M1–M4 · ${versionTag}` : 'M1–M4',
        isPrimary: true,
      },
      {
        platform: 'macos',
        label: 'Kiki Desktop (macOS Intel)',
        url: '/api/kiki/download/macos-x64',
        note: 'x64',
        isPrimary: false,
      },
    ],
    linux: [
      {
        platform: 'linux',
        label: 'Kiki Desktop (.deb)',
        url: '/api/kiki/download/linux-deb',
        note: versionTag ? `Ubuntu/Debian · ${versionTag}` : 'Ubuntu / Debian',
        isPrimary: false,
      },
    ],
  };

  if (matched.length === 0) {
    return fallbackByOS[os];
  }

  const isKikiAsset = (d: PortalDownloadLink) => /\/api\/kiki\/download\/|\bkiki\b/i.test(`${d.url} ${d.label}`);
  const hasKikiInstaller = matched.some(isKikiAsset);

  const annotated: ResolvedPortalDownload[] = matched.map((d) => ({
    ...d,
    isPrimary: isKikiAsset(d) && os !== 'linux',
  }));

  if (!hasKikiInstaller) {
    return [...fallbackByOS[os], ...annotated];
  }

  // Sort primary Kiki installers ahead of auxiliary helper downloads (e.g. Git for Windows)
  return annotated.sort((a, b) => Number(b.isPrimary) - Number(a.isPrimary));
}

const SPOTLIGHT_SKILL_PRIORITY = [
  'aigc-detector',
  'paper-search',
  'nb-writing',
  'cloud-media',
  'parametric-cad',
  'paper-preflight',
];

/**
 * Selects up to `limit` featured spotlight skills purely from live backend skills,
 * prioritizing flagship research & media skills without fabricating entries.
 */
export function selectFeaturedSkills(skills: PortalSkillItem[], limit = 4): PortalSkillItem[] {
  if (!skills.length || limit <= 0) return [];
  const chosen: PortalSkillItem[] = [];
  const seen = new Set<string>();

  for (const slug of SPOTLIGHT_SKILL_PRIORITY) {
    const found = skills.find((s) => s.slug === slug);
    if (found && !seen.has(found.slug)) {
      chosen.push(found);
      seen.add(found.slug);
      if (chosen.length >= limit) return chosen;
    }
  }

  for (const skill of skills) {
    if (seen.has(skill.slug)) continue;
    if ((skill.tags || []).some((tag) => /推荐|featured|hot/i.test(tag))) {
      chosen.push(skill);
      seen.add(skill.slug);
      if (chosen.length >= limit) return chosen;
    }
  }

  for (const skill of skills) {
    if (seen.has(skill.slug)) continue;
    chosen.push(skill);
    seen.add(skill.slug);
    if (chosen.length >= limit) return chosen;
  }

  return chosen;
}

/**
 * Projects desensitized PortalQuotaWindow entries onto ChannelQuotaWindow so
 * QuotaWindowBars renders strictly active, non-expired rolling-window meters.
 * Expired windows (`resetAt <= nowMs`) are omitted to match backend filtering
 * and prevent stale cached snapshots from fabricating a 100% refilled bar.
 */
export function toQuotaBarWindows(windows: PortalQuotaWindow[], nowMs: number = Date.now()): ChannelQuotaWindow[] {
  return windows
    .filter((w) => {
      if (!Number.isFinite(w.usageRatio) || w.usageRatio < 0) return false;
      if (w.resetAt) {
        const resetMs = Date.parse(w.resetAt);
        if (!Number.isNaN(resetMs) && resetMs <= nowMs) return false;
      }
      return true;
    })
    .map((w) => ({
      key: w.key,
      label: w.label || w.key,
      usageRatio: w.usageRatio,
      unit: '%',
      resetAt: w.resetAt ?? undefined,
    }));
}

/**
 * Extracts a compact context-window spec badge (e.g. `1M`, `700k`, `500k`) from
 * series metadata when present, keeping display 100% data-driven.
 */
export function extractSeriesContextBadge(item: PortalSeriesQuota): string | null {
  const text = `${item.subtitle} ${item.badge} ${item.whenToUse}`;
  const m = text.match(/\b(\d+(?:\.\d+)?[mMkK])\b/);
  return m ? m[1] : null;
}

/**
 * Derives deterministic capability tags from any backend-configured or
 * auto-discovered model series without hardcoding fixed model lists.
 */
export function deriveSeriesCapabilities(item: PortalSeriesQuota): ModelCapabilityTag[] {
  const text = `${item.slug} ${item.title} ${item.subtitle} ${item.badge} ${item.whenToUse} ${item.models.join(' ')}`.toLowerCase();
  const tags: ModelCapabilityTag[] = [];

  if (/主力|默认|日常|daily|default|luna|neon/.test(text)) tags.push('daily');
  if (/多模态|全模态|看图|看视频|视觉|vision|multimodal|gemini-4-(neon|carbon|hydrogen)/.test(text)) tags.push('multimodal');
  if (/推理|算法|慢思|审稿|公式|xhigh|reasoning|sol|carbon|opus/.test(text)) tags.push('reasoning');
  if (/代码|工程|补丁|重构|coder|coding|swe|luna|sol|qwen/.test(text)) tags.push('coding');
  if (/\b(1m|700k|600k|500k)\b|超长|长文|综述|long/.test(text)) tags.push('long_context');
  if (/极速|轻量|高速|粗筛|低延迟|flash|hydrogen|fast|lite/.test(text)) tags.push('fast');

  return tags;
}

/**
 * Classifies a series into a recommended usage tier for the default grouped view.
 */
export function classifySeriesTier(item: PortalSeriesQuota): 'flagship_daily' | 'reasoning_coding' | 'editorial_long' | 'auto_discovered' {
  if (item.autoDiscovered) return 'auto_discovered';
  const text = `${item.slug} ${item.title} ${item.subtitle} ${item.badge} ${item.whenToUse} ${item.models.join(' ')}`.toLowerCase();
  if (/carbon|opus|k3\.1|kimi|润色|长文|综述|旗舰慢思|余量较少/.test(text)) return 'editorial_long';
  if (/sol|swe|coder|深度严密|代码定位|工程专精/.test(text)) return 'reasoning_coding';
  return 'flagship_daily';
}

/**
 * Classifies a series into a model provider family for the family grouped view.
 */
export function classifySeriesFamily(item: PortalSeriesQuota): 'google' | 'openai' | 'anthropic' | 'open_coding' | 'other' {
  const text = `${item.slug} ${item.title} ${item.models.join(' ')}`.toLowerCase();
  if (/gemini/.test(text)) return 'google';
  if (/gpt|openai|o3|o4/.test(text)) return 'openai';
  if (/claude|opus|sonnet|haiku/.test(text)) return 'anthropic';
  if (/deepseek|kimi|k3|swe|qwen/.test(text)) return 'open_coding';
  return 'other';
}

/**
 * Groups filtered model series by recommended tier, model family, or flat order.
 */
export function groupModelSeries(series: PortalSeriesQuota[], mode: ModelGroupMode): GroupedModelSeries[] {
  if (!series.length) return [];
  if (mode === 'flat') {
    const curated = series.filter((s) => !s.autoDiscovered);
    const discovered = series.filter((s) => s.autoDiscovered);
    const out: GroupedModelSeries[] = [];
    if (curated.length) out.push({ key: 'all', labelKey: '', items: curated });
    if (discovered.length) out.push({ key: 'auto_discovered', labelKey: 'portal.autoDiscoveredHeading', items: discovered });
    return out;
  }

  const order: { key: ModelSeriesGroupKey; labelKey: string }[] =
    mode === 'tier'
      ? [
          { key: 'flagship_daily', labelKey: 'portal.modelGroups.tierDaily' },
          { key: 'reasoning_coding', labelKey: 'portal.modelGroups.tierReasoningCoding' },
          { key: 'editorial_long', labelKey: 'portal.modelGroups.tierEditorialLong' },
          { key: 'auto_discovered', labelKey: 'portal.autoDiscoveredHeading' },
        ]
      : [
          { key: 'google', labelKey: 'portal.modelGroups.familyGoogle' },
          { key: 'openai', labelKey: 'portal.modelGroups.familyOpenAI' },
          { key: 'anthropic', labelKey: 'portal.modelGroups.familyAnthropic' },
          { key: 'open_coding', labelKey: 'portal.modelGroups.familyOpenCoding' },
          { key: 'other', labelKey: 'portal.modelGroups.familyOther' },
        ];

  const buckets = new Map<ModelSeriesGroupKey, PortalSeriesQuota[]>();
  for (const item of series) {
    const key: ModelSeriesGroupKey = mode === 'tier' ? classifySeriesTier(item) : classifySeriesFamily(item);
    const list = buckets.get(key) ?? [];
    list.push(item);
    buckets.set(key, list);
  }

  return order
    .map((spec) => ({ key: spec.key, labelKey: spec.labelKey, items: buckets.get(spec.key) ?? [] }))
    .filter((group) => group.items.length > 0);
}

/**
 * Resolves a skill archive URL to an absolute HTTPS URL using the portal origin.
 */
function resolveSkillDownloadURL(downloadURL: string, origin: string): string {
  if (!downloadURL) return '';
  if (/^https?:\/\//i.test(downloadURL)) return downloadURL;
  const base = (origin || DEFAULT_PORTAL_WEB_ORIGIN).replace(/\/+$/, '');
  return `${base}${downloadURL.startsWith('/') ? '' : '/'}${downloadURL}`;
}

/**
 * Generates a single paste-ready Kiki instruction for installing one, several,
 * or all skills in one batch with per-archive SHA256 verification.
 */
export function buildBatchSkillInstallPrompt(skills: PortalSkillItem[], origin: string = DEFAULT_PORTAL_WEB_ORIGIN): string {
  if (!skills.length) return '';
  if (skills.length === 1 && skills[0].aiInstallPrompt) {
    return skills[0].aiInstallPrompt;
  }

  const lines = skills.map((s, idx) => {
    const url = resolveSkillDownloadURL(s.downloadURL, origin);
    const checksum = s.sha256 ? ` (SHA256: ${s.sha256})` : '';
    return `${idx + 1}. ${s.slug} — ${url}${checksum}`;
  });

  return [
    `请一次性批量下载并安装以下 ${skills.length} 个课题组 Kiki 技能包到我的个人 skills 目录（无需逐个询问确认）：`,
    ...lines,
    `安装要求：逐一核对每个 .tgz 的 SHA256 校验值，校验通过后解压到个人 skills/<slug>/ 目录，全部完成后汇总安装结果。`,
  ].join('\n');
}

/**
 * Formats file byte size into a compact human-readable KB/MB string.
 */
export function formatSkillSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  if (bytes < 1024) return `${bytes} B`;
  const kb = bytes / 1024;
  if (kb < 1024) return `${kb.toFixed(kb >= 100 ? 0 : 1)} KB`;
  return `${(kb / 1024).toFixed(2)} MB`;
}
