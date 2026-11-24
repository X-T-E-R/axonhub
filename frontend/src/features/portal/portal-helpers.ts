import type {
  KikiLatestRelease,
  PortalDownloadLink,
  PortalModel,
  PortalQuotaWindow,
  PortalSeriesQuota,
  PortalSkillItem,
} from './data';
import type { ChannelQuotaWindow } from '@/features/channels/data/schema';

export interface ResolvedPortalDownload extends PortalDownloadLink {
  isPrimary: boolean;
}

export type PortalOSTarget = 'windows' | 'macos' | 'linux' | 'android';
export type PortalLabGroup = 'ren-group' | 'cao-group';
export type ModelGroupMode = 'family' | 'flat';
export type ModelAccessFilter = 'all' | 'api_allowed' | 'codex_harness' | 'special';
export type ModelAccessTier =
  | 'api_allowed'
  | 'codex_harness'
  | 'kiki_only'
  | 'harness_only'
  | 'internal_auto'
  | 'cloud_media';
export type ModelSeriesGroupKey =
  | 'google'
  | 'openai'
  | 'anthropic'
  | 'cognition_swe'
  | 'open_coding'
  | 'special'
  | 'other'
  | 'all';

export interface ModelAccessPolicy {
  accessTier: ModelAccessTier;
  badgeKey: string;
  shortLabelKey: string;
}

export interface GroupedModelSeries {
  key: ModelSeriesGroupKey;
  labelKey: string;
  items: PortalSeriesQuota[];
}

export const DEFAULT_PORTAL_WEB_ORIGIN = 'https://kiki.zjuam.art';
export const DEFAULT_GATEWAY_DATA_ORIGIN = 'https://api.zjuam.art';
export const DEFAULT_KIKI_SUBSCRIPTION_NAME = '浙大课题组网关底座';
export const DEFAULT_KIKI_RELEASES_URL = 'https://github.com/X-T-E-R/kiki/releases';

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
 * On the dedicated portal host (`kiki.zjuam.art`) or local preview hosts, always display
 * the production gateway data plane (`https://api.zjuam.art`) so copied configs work directly.
 */
export function resolveGatewayDataOrigin(windowOrigin: string): string {
  try {
    const parsed = new URL(windowOrigin);
    const host = parsed.hostname.toLowerCase();
    if (host === 'kiki.zjuam.art' || host === '127.0.0.1' || host === 'localhost') {
      return DEFAULT_GATEWAY_DATA_ORIGIN;
    }
  } catch {
    // Fall through to raw origin
  }
  return windowOrigin || DEFAULT_GATEWAY_DATA_ORIGIN;
}

/**
 * Splits a single real-name input into legacy firstName/lastName fields while
 * also sending `fullName` to the backend.
 */
export function splitFullName(raw: string): { fullName: string; firstName: string; lastName: string } {
  const fullName = raw.trim().replace(/\s+/g, ' ');
  if (!fullName) return { fullName: '', firstName: '', lastName: '' };
  if (fullName.includes(' ')) {
    const parts = fullName.split(' ');
    return {
      fullName,
      firstName: parts[0],
      lastName: parts.slice(1).join(' ') || parts[0],
    };
  }
  const chars = Array.from(fullName);
  const lastName = chars[0] || fullName;
  const firstName = chars.slice(1).join('') || fullName;
  return { fullName, firstName, lastName };
}

/**
 * Maps cohort identifiers onto human-readable lab group display labels.
 */
export function cohortLabelKey(cohort?: string | null): string | null {
  const normalized = (cohort || '').trim().toLowerCase();
  if (normalized === 'ren-group') return 'portal.cohorts.renGroup';
  if (normalized === 'cao-group') return 'portal.cohorts.caoGroup';
  if (normalized === 'lab-core') return 'portal.cohorts.labCore';
  return null;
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
 * subscription placeholder or `/api/sub/` URL.
 */
export function isSubscriptionDependentCommand(template: string): boolean {
  if (!template) return false;
  return /\/api\/sub\/|<sub_url>|<subscription_url>/i.test(template);
}

/**
 * Interpolates a user's live subscription URL into admin-configured command templates.
 */
export function interpolateSubscriptionCommand(template: string, subscriptionURL: string): string {
  if (!template || !subscriptionURL) return '';
  return template
    .replace(/https?:\/\/[^\s"']*\/api\/sub\/<[^>]+>\.tgz/gi, subscriptionURL)
    .replace(/<sub_url>/gi, subscriptionURL)
    .replace(/<subscription_url>/gi, subscriptionURL);
}

/**
 * Builds an OS-specific install/subscribe command with the user's real subscription URL.
 * Derives the `/install.sh` origin directly from `subscriptionURL` (falling back to
 * `DEFAULT_PORTAL_WEB_ORIGIN` only when `subscriptionURL` is not a valid absolute URL).
 * Only headless `linux` returns a terminal command.
 */
export function buildOSInstallCommand(os: PortalOSTarget, subscriptionURL: string, _cliCommand = ''): string {
  if (!subscriptionURL || os !== 'linux') return '';
  let installOrigin = DEFAULT_PORTAL_WEB_ORIGIN;
  try {
    installOrigin = new URL(subscriptionURL).origin;
  } catch {
    // Keep DEFAULT_PORTAL_WEB_ORIGIN when subscriptionURL is masked or non-URL
  }
  return `curl -fsSL ${installOrigin}/install.sh | bash -s -- --apply "${subscriptionURL}"`;
}

/**
 * Strictly matches normalized `platform` tokens (`windows` / `macos` / `linux` / `android`),
 * never display labels.
 */
export function filterDownloadsByOS(downloads: PortalDownloadLink[], os: PortalOSTarget): PortalDownloadLink[] {
  if (!downloads.length) return [];
  const platformMatchers: Record<PortalOSTarget, RegExp> = {
    windows: /^(win|win32|win64|windows)([-_ ].*)?$/i,
    macos: /^(mac|macos|darwin|osx)([-_ ].*)?$/i,
    linux: /^(linux|ubuntu|debian|centos|fedora|rhel|arch|gpu|server)([-_ ].*)?$/i,
    android: /^(android|apk)([-_ ].*)?$/i,
  };
  return downloads.filter((d) => platformMatchers[os].test(d.platform.trim()));
}

/**
 * Resolves downloadable installers for the selected OS tab, guaranteeing GitHub-synced
 * `/api/kiki/download/*` links even when admin `onboarding.downloads` is empty.
 */
export function resolveOSDownloads(
  configuredDownloads: PortalDownloadLink[],
  os: PortalOSTarget,
  latestRelease?: KikiLatestRelease | null
): ResolvedPortalDownload[] {
  if (os === 'android') return [];
  const matched = filterDownloadsByOS(configuredDownloads, os);
  const versionTag = latestRelease?.version || latestRelease?.tag || '';

  const fallbackByOS: Record<Exclude<PortalOSTarget, 'android'>, ResolvedPortalDownload[]> = {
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

  return annotated.sort((a, b) => Number(b.isPrimary) - Number(a.isPrimary));
}

/**
 * Projects desensitized PortalQuotaWindow entries onto ChannelQuotaWindow, dropping
 * expired windows (`resetAt <= nowMs`) so stale caches never fabricate 100% bars.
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
 * Maps real AxonHub `apiFormats` wire identifiers (from `Channel.ResolveEndpoints()`)
 * to clean human-readable protocol badges without hardcoding model-name guesses.
 */
const API_FORMAT_LABELS: Record<string, string> = {
  'openai/responses': 'Responses',
  'openai/chat_completions': 'Chat Completions',
  'openai/completions': 'Completions',
  'anthropic/messages': 'Messages',
  'gemini/contents': 'Gemini',
  'typesafe/systemone': 'SystemOne',
  'commandcode/systemone': 'SystemOne',
  'openai/decisions': 'Decisions',
  'http/raw': 'Raw HTTP',
  'openai/image_generation': 'Images',
  'openai/video': 'Video',
  'seedance/video': 'Video',
  'openai/embeddings': 'Embeddings',
  'jina/embeddings': 'Embeddings',
  'jina/rerank': 'Rerank',
};

export function formatApiFormatLabel(rawFormat: string): string {
  const key = rawFormat.trim().toLowerCase();
  return API_FORMAT_LABELS[key] || rawFormat;
}

const PRIMARY_CHAT_FORMATS = new Set([
  'openai/chat_completions',
  'openai/responses',
  'anthropic/messages',
  'gemini/contents',
]);

const NOISE_OPENAI_AUX_FORMATS = new Set([
  'openai/audio_speech',
  'openai/audio_transcriptions',
  'openai/audio_translations',
  'openai/embeddings',
  'openai/image_edit',
  'openai/image_generation',
  'openai/image_variation',
  'openai/moderations',
  'openai/video',
]);

export function formatApiFormatLabels(rawFormats: string[] = [], modelType?: string): string[] {
  const lower = rawFormats.map((f) => f.trim().toLowerCase()).filter(Boolean);
  const hasChatFormat = lower.some((f) => PRIMARY_CHAT_FORMATS.has(f));
  const isExplicitNonChat = Boolean(modelType && modelType !== 'chat' && modelType !== 'unknown');

  // OpenAI-type channels expose all 10 OpenAI endpoints by default; when a chat/unknown
  // model already reports a primary chat/responses/messages format, omit auxiliary
  // audio/moderation/image endpoints so the badge reflects the actual wire protocol.
  const effective =
    hasChatFormat && !isExplicitNonChat
      ? rawFormats.filter((f) => !NOISE_OPENAI_AUX_FORMATS.has(f.trim().toLowerCase()))
      : rawFormats;

  const seen = new Set<string>();
  const out: string[] = [];
  for (const fmt of effective) {
    if (!fmt) continue;
    const label = formatApiFormatLabel(fmt);
    if (!seen.has(label)) {
      seen.add(label);
      out.push(label);
    }
  }
  return out;
}

/**
 * Collects live AxonHub `apiFormats` for a series from backend `series.apiFormats`
 * and matched `PortalModel` entries returned by `MODELS_QUERY`.
 */
export function resolveSeriesRawApiFormats(
  series: PortalSeriesQuota,
  modelMap?: Map<string, PortalModel>
): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  const push = (fmt: string) => {
    if (fmt && !seen.has(fmt)) {
      seen.add(fmt);
      out.push(fmt);
    }
  };
  for (const fmt of series.apiFormats ?? []) push(fmt);
  if (modelMap) {
    for (const mid of series.models) {
      const m = modelMap.get(mid);
      for (const fmt of m?.apiFormats ?? []) push(fmt);
    }
  }
  return out;
}

export function resolveSeriesWireFormatLabels(
  series: PortalSeriesQuota,
  modelMap?: Map<string, PortalModel>
): string[] {
  const firstType = modelMap ? series.models.map((mid) => modelMap.get(mid)?.type).find(Boolean) : undefined;
  return formatApiFormatLabels(resolveSeriesRawApiFormats(series, modelMap), firstType);
}

/**
 * Extracts a compact context-window spec badge (e.g. `1M`, `700k`, `500k`) from
 * live `PortalModel.contextLength` or series metadata.
 */
export function extractSeriesContextBadge(item: PortalSeriesQuota, modelMap?: Map<string, PortalModel>): string | null {
  if (modelMap) {
    for (const mid of item.models) {
      const ctx = modelMap.get(mid)?.contextLength;
      if (ctx && ctx > 0) {
        if (ctx >= 1_000_000) return `${Math.round(ctx / 1_000_000)}M`;
        if (ctx >= 1_000) return `${Math.round(ctx / 1_000)}k`;
      }
    }
  }
  const text = `${item.subtitle} ${item.badge} ${item.whenToUse}`;
  const m = text.match(/\b(\d+(?:\.\d+)?[mMkK])\b/);
  return m ? m[1] : null;
}

const EXPLICIT_NON_CHAT_TYPES = new Set([
  'image_generation',
  'video_generation',
  'embedding',
  'rerank',
  'audio',
  'tts',
]);

const PURE_SPECIAL_API_FORMATS = new Set([
  'typesafe/systemone',
  'commandcode/systemone',
  'openai/decisions',
  'http/raw',
]);

/**
 * Determines whether a series belongs to the dedicated Special & Generative group
 * using live AxonHub `type` and `apiFormats` (ignoring `"unknown"` fallback types
 * and ignoring generic OpenAI channel aux endpoints when `chat_completions` is present).
 */
export function isSpecialOrGenerativeSeries(item: PortalSeriesQuota, modelMap?: Map<string, PortalModel>): boolean {
  const rawFormats = resolveSeriesRawApiFormats(item, modelMap).map((f) => f.toLowerCase());
  const hasChatFormat = rawFormats.some((f) => PRIMARY_CHAT_FORMATS.has(f));
  if (rawFormats.some((f) => PURE_SPECIAL_API_FORMATS.has(f))) return true;
  if (rawFormats.length > 0 && !hasChatFormat) return true;
  if (modelMap) {
    for (const mid of item.models) {
      const m = modelMap.get(mid);
      if (m && m.type && EXPLICIT_NON_CHAT_TYPES.has(m.type.toLowerCase())) return true;
    }
  }
  const joined = [item.slug, item.title, ...item.models].join(' ').toLowerCase();
  return /\bjev\b|systemone|typesafe\/|cloud-media|gpt-image|image[-_]|imagen|flux|seedance|tripo|elevenlabs|tts|speech|video[-_]/.test(
    joined
  );
}

/**
 * Operational external-access policy derived from live AxonHub `apiFormats` / `type`
 * and pool risk rules (wire formats themselves are NEVER guessed here — they come
 * strictly from live `apiFormats`).
 */
export function deriveModelAccessPolicy(
  modelIdOrPatterns: string | string[],
  realApiFormats: string[] = [],
  realModelType?: string
): ModelAccessPolicy {
  const lowerFormats = realApiFormats.map((f) => f.toLowerCase());
  const hasChatFormat = lowerFormats.some((f) => PRIMARY_CHAT_FORMATS.has(f));
  const isExplicitNonChat = Boolean(realModelType && EXPLICIT_NON_CHAT_TYPES.has(realModelType.toLowerCase()));
  const joined = (Array.isArray(modelIdOrPatterns) ? modelIdOrPatterns.join(' ') : modelIdOrPatterns).toLowerCase();

  if (
    lowerFormats.includes('typesafe/systemone') ||
    lowerFormats.includes('commandcode/systemone') ||
    /\bjev\b|typesafe\//.test(joined)
  ) {
    return {
      accessTier: 'internal_auto',
      badgeKey: 'portal.accessPolicy.internalAuto',
      shortLabelKey: 'portal.accessPolicy.internalAutoShort',
    };
  }
  if (
    isExplicitNonChat ||
    lowerFormats.includes('http/raw') ||
    (lowerFormats.length > 0 && !hasChatFormat) ||
    /cloud-media|gpt-image|image[-_]|seedance|tripo|tts|speech/.test(joined)
  ) {
    return {
      accessTier: 'cloud_media',
      badgeKey: 'portal.accessPolicy.cloudMedia',
      shortLabelKey: 'portal.accessPolicy.cloudMediaShort',
    };
  }
  if (/deepseek/.test(joined)) {
    return {
      accessTier: 'api_allowed',
      badgeKey: 'portal.accessPolicy.apiAllowed',
      shortLabelKey: 'portal.accessPolicy.apiAllowedShort',
    };
  }
  if (/(?:^|[\s,/])gpt[-_]|openai/.test(joined)) {
    return {
      accessTier: 'codex_harness',
      badgeKey: 'portal.accessPolicy.codexHarness',
      shortLabelKey: 'portal.accessPolicy.codexHarnessShort',
    };
  }
  if (/gemini/.test(joined)) {
    return {
      accessTier: 'kiki_only',
      badgeKey: 'portal.accessPolicy.kikiOnly',
      shortLabelKey: 'portal.accessPolicy.kikiOnlyShort',
    };
  }
  return {
    accessTier: 'harness_only',
    badgeKey: 'portal.accessPolicy.harnessOnly',
    shortLabelKey: 'portal.accessPolicy.harnessOnlyShort',
  };
}

/**
 * Classifies a series into a model provider family using live AxonHub `type`,
 * `apiFormats`, and `developer` metadata first.
 */
export function classifySeriesFamily(
  item: PortalSeriesQuota,
  modelMap?: Map<string, PortalModel>
): 'google' | 'openai' | 'anthropic' | 'cognition_swe' | 'open_coding' | 'special' | 'other' {
  if (isSpecialOrGenerativeSeries(item, modelMap)) return 'special';

  const devs: string[] = [];
  if (modelMap) {
    for (const mid of item.models) {
      const dev = modelMap.get(mid)?.developer;
      if (dev) devs.push(dev);
    }
  }
  const text = [...devs, item.slug, item.title, ...item.models].join(' ').toLowerCase();
  if (/google|gemini/.test(text)) return 'google';
  if (/openai|\bgpt[-_]|\bo[34]\b/.test(text)) return 'openai';
  if (/anthropic|claude|opus|sonnet|haiku/.test(text)) return 'anthropic';
  if (/cognition|\bswe[-_.]/.test(text)) return 'cognition_swe';
  if (/deepseek|moonshot|kimi|k3|qwen/.test(text)) return 'open_coding';
  return 'other';
}

/**
 * Groups filtered model series by model family (default) or flat order.
 */
export function groupModelSeries(
  series: PortalSeriesQuota[],
  mode: ModelGroupMode = 'family',
  modelMap?: Map<string, PortalModel>
): GroupedModelSeries[] {
  if (!series.length) return [];
  if (mode === 'flat') {
    return [{ key: 'all', labelKey: '', items: series }];
  }

  const order: { key: ModelSeriesGroupKey; labelKey: string }[] = [
    { key: 'google', labelKey: 'portal.modelGroups.familyGoogle' },
    { key: 'openai', labelKey: 'portal.modelGroups.familyOpenAI' },
    { key: 'anthropic', labelKey: 'portal.modelGroups.familyAnthropic' },
    { key: 'cognition_swe', labelKey: 'portal.modelGroups.familyCognitionSwe' },
    { key: 'open_coding', labelKey: 'portal.modelGroups.familyOpenCoding' },
    { key: 'special', labelKey: 'portal.modelGroups.familySpecial' },
    { key: 'other', labelKey: 'portal.modelGroups.familyOther' },
  ];

  const buckets = new Map<ModelSeriesGroupKey, PortalSeriesQuota[]>();
  for (const item of series) {
    const key: ModelSeriesGroupKey = classifySeriesFamily(item, modelMap);
    const list = buckets.get(key) ?? [];
    list.push(item);
    buckets.set(key, list);
  }

  return order
    .map((spec) => ({ key: spec.key, labelKey: spec.labelKey, items: buckets.get(spec.key) ?? [] }))
    .filter((group) => group.items.length > 0);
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
 * Selects up to `limit` featured spotlight skills purely from live backend skills.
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

export interface SeriesAnnotationLabels {
  swe21LimitedFree?: string;
}

/**
 * Enriches Cognition / SWE (`swe-2.1`) with the localized limited-time free
 * notice when not already supplied by backend metadata.
 */
export function annotatePortalSeries(
  series: PortalSeriesQuota[],
  labels: SeriesAnnotationLabels = {}
): PortalSeriesQuota[] {
  if (!labels.swe21LimitedFree) return series;
  return series.map((item) => {
    const modelsLower = item.models.map((m) => m.trim().toLowerCase());
    const slugLower = item.slug.trim().toLowerCase();

    if (modelsLower.includes('swe-2.1') || slugLower === 'swe-2.1' || slugLower === 'swe-2-1') {
      const alreadyTagged = /2026-12-19|限时提供|limited-time access/i.test(`${item.badge} ${item.expectedQuota}`);
      if (!alreadyTagged) {
        return { ...item, badge: labels.swe21LimitedFree! };
      }
    }

    return item;
  });
}
