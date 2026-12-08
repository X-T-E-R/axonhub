import type {
  KikiLatestRelease,
  PortalDownloadLink,
  PortalModel,
  PortalPersonalModelQuota,
  PortalQuotaWindow,
  PortalSeriesQuota,
  PortalSkillItem,
} from './data';
import type { ChannelQuotaWindow } from '@/features/channels/data/schema';
import { formatRelativeReset, localeForQuotaLanguage } from '@/lib/quota-format';
import type { TFunction } from 'i18next';

export interface ResolvedPortalDownload extends PortalDownloadLink {
  isPrimary: boolean;
  fallbackUrl?: string;
  fallbackKind?: 'github' | 'github-public' | 'official';
}

export type PortalOSTarget = 'windows' | 'macos' | 'linux' | 'android';
export type PortalLabGroup = 'ren-group' | 'cao-group';
export type ModelGroupMode = 'family' | 'flat';
export type PortalHarnessSurface = 'kiki' | 'codex' | 'other_harness' | 'api';
export type ModelAccessFilter = 'all' | PortalHarnessSurface | 'special';
export type ModelAccessTier =
  | 'api_allowed'
  | 'codex_harness'
  | 'other_harness'
  | 'kiki_only'
  | 'internal_auto'
  | 'cloud_media';

export type CodexAuthMode = 'bearer' | 'env';
export type CodexEnvOS = 'windows' | 'unix';
export type CodexTasteInstallMode = 'windows' | 'unix' | 'git';

export const CODEX_PROVIDER_ID = 'zju_lab';
export const CODEX_ENV_KEY = 'ZJU_LAB_API_KEY';
export const CODEX_TASTE_REPO_URL = 'https://github.com/NB-Corp/gpt-with-taste';
export const CODEX_TASTE_ARCHIVE_PATH = '/api/codex/gpt-with-taste.tgz';
export const CODEX_TASTE_INSTALL_CMD =
  'git clone https://github.com/NB-Corp/gpt-with-taste.git && cd gpt-with-taste && node scripts/install.mjs --hooks';
export const GIT_FOR_WINDOWS_MIRROR_URL = 'https://registry.npmmirror.com/binary.html?path=git-for-windows/';
export const GIT_FOR_WINDOWS_OFFICIAL_URL = 'https://gitforwindows.org/';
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
  supportedSurfaces: PortalHarnessSurface[];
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
 * Builds the battle-tested OpenAI Codex desktop / CLI `~/.codex/config.toml`
 * targeting the ZJU Lab Gateway (`model_provider = "zju_lab"`).
 * Defaults to `bearer` mode (`experimental_bearer_token`) so Windows/macOS
 * desktop GUI apps work immediately without shell environment variable issues.
 */
export function buildCodexConfigToml(
  baseOrigin: string,
  modelID: string = 'gpt-6.2-sol',
  secretOrMasked: string = 'ah-••••••••',
  authMode: CodexAuthMode = 'bearer'
): string {
  const cleanBase = (baseOrigin || DEFAULT_GATEWAY_DATA_ORIGIN).replace(/\/+$/, '');
  const v1URL = cleanBase.endsWith('/v1') ? cleanBase : `${cleanBase}/v1`;
  const modelHint = modelID === 'gpt-6.2-sol' ? ' # 日常高频极速可改为 "gpt-6-luna"' : '';
  const authLine =
    authMode === 'env'
      ? `env_key = ${JSON.stringify(CODEX_ENV_KEY)}`
      : `experimental_bearer_token = ${JSON.stringify(secretOrMasked || 'ah-••••••••')}`;

  return [
    `model = ${JSON.stringify(modelID)}${modelHint}`,
    'model_reasoning_effort = "high"',
    'model_context_window = 600000',
    'model_auto_compact_token_limit = 400000',
    'approvals_reviewer = "auto_review"',
    `model_provider = ${JSON.stringify(CODEX_PROVIDER_ID)}`,
    '',
    '[agents]',
    'max_concurrent_threads_per_session = 15',
    'default_subagent_reasoning_effort = "medium"',
    '',
    `[model_providers.${CODEX_PROVIDER_ID}]`,
    'name = "ZJU Lab Gateway"',
    `base_url = ${JSON.stringify(v1URL)}`,
    `model_catalog_url = ${JSON.stringify(`${v1URL}/models`)}`,
    'wire_api = "responses"',
    authLine,
    'supports_websockets = false',
    'stream_idle_timeout_ms = 300000',
  ].join('\n');
}

/**
 * Builds an OS-specific shell command to persist `ZJU_LAB_API_KEY` for optional
 * CLI / Git-dotfiles `env_key` mode.
 */
export function buildCodexEnvCommand(os: CodexEnvOS, secretOrMasked: string): string {
  const val = secretOrMasked || 'ah-••••••••';
  if (os === 'windows') {
    const psEscaped = val.replace(/`/g, '``').replace(/"/g, '`"').replace(/\$/g, '`$');
    return `[Environment]::SetEnvironmentVariable("${CODEX_ENV_KEY}", "${psEscaped}", "User"); $env:${CODEX_ENV_KEY} = "${psEscaped}"`;
  }
  const shEscaped = val.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\$/g, '\\$').replace(/`/g, '\\`');
  return `grep -q '${CODEX_ENV_KEY}=' ~/.zshrc 2>/dev/null && sed -i.bak 's|^export ${CODEX_ENV_KEY}=.*|export ${CODEX_ENV_KEY}="${shEscaped}"|' ~/.zshrc || printf '\\nexport ${CODEX_ENV_KEY}="%s"\\n' "${shEscaped}" >> ~/.zshrc; export ${CODEX_ENV_KEY}="${shEscaped}"`;
}

/**
 * Resolves the public portal web origin (`https://kiki.zjuam.art` on localhost/preview)
 * so mirror download commands copied during local previews or on production work directly.
 */
export function resolvePortalWebOrigin(windowOrigin: string): string {
  try {
    const parsed = new URL(windowOrigin);
    const host = parsed.hostname.toLowerCase();
    if (host === '127.0.0.1' || host === 'localhost') {
      return DEFAULT_PORTAL_WEB_ORIGIN;
    }
    return `${parsed.protocol}//${parsed.host}`;
  } catch {
    return DEFAULT_PORTAL_WEB_ORIGIN;
  }
}

/**
 * Builds the `GPT with Taste` install command for Codex Desktop / CLI.
 * Defaults to the campus/domestic portal `.tgz` mirror (using `-o` + `tar.exe -xzf`
 * on Windows so PowerShell 5.1 never corrupts binary stdin pipes), with `git clone`
 * kept as an optional alternative.
 */
export function buildCodexTasteCommand(
  mode: CodexTasteInstallMode = 'windows',
  portalOrigin: string = DEFAULT_PORTAL_WEB_ORIGIN
): string {
  if (mode === 'git') {
    return CODEX_TASTE_INSTALL_CMD;
  }
  const cleanOrigin = resolvePortalWebOrigin(portalOrigin).replace(/\/+$/, '');
  const archiveURL = `${cleanOrigin}${CODEX_TASTE_ARCHIVE_PATH}`;
  if (mode === 'windows') {
    return `curl.exe -fsSL ${archiveURL} -o gpt-with-taste.tgz; tar.exe -xzf gpt-with-taste.tgz; cd gpt-with-taste; node scripts/install.mjs --hooks`;
  }
  return `curl -fsSL ${archiveURL} | tar -xz && cd gpt-with-taste && node scripts/install.mjs --hooks`;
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
 * Resolves downloadable installers for the selected OS tab, guaranteeing campus/domestic
 * GitHub-free `/api/kiki/mirror/*` primary links (with `/api/kiki/download/*` GitHub direct
 * fallback) and the domestic Git for Windows mirror even when `onboarding.downloads` has
 * legacy `/api/kiki/download/*` or `gitforwindows.org` URLs or is empty.
 */
export function resolveOSDownloads(
  configuredDownloads: PortalDownloadLink[],
  os: PortalOSTarget,
  latestRelease?: KikiLatestRelease | null
): ResolvedPortalDownload[] {
  if (os === 'android') return [];
  const matched = filterDownloadsByOS(configuredDownloads, os);
  const specialTargets = latestRelease?.specialTargets;
  const specialWindows = os === 'windows' && specialTargets?.['windows-x64'] !== undefined;
  const versionTag = latestRelease?.specialEdition ? '' : latestRelease?.version || latestRelease?.tag || '';

  const fallbackByOS: Record<Exclude<PortalOSTarget, 'android'>, ResolvedPortalDownload[]> = {
    windows: [
      {
        platform: 'windows',
        label: 'Kiki 桌面版 (Windows x64)',
        url: '/api/kiki/mirror/windows-x64',
        note: versionTag ? `本站镜像直连 · 免连 GitHub · ${versionTag}` : '本站镜像直连 · 免连 GitHub',
        isPrimary: true,
        fallbackUrl: '/api/kiki/download/windows-x64',
        fallbackKind: 'github',
      },
      {
        platform: 'windows',
        label: 'Git for Windows（国内镜像直连）',
        url: GIT_FOR_WINDOWS_MIRROR_URL,
        note: '供 Bash 工具运行脚本 · 免连 GitHub',
        isPrimary: false,
        fallbackUrl: GIT_FOR_WINDOWS_OFFICIAL_URL,
        fallbackKind: 'official',
      },
    ],
    macos: [
      {
        platform: 'macos',
        label: 'Kiki 桌面版 (macOS Apple Silicon)',
        url: '/api/kiki/mirror/macos-arm64',
        note: versionTag ? `本站镜像直连 · M1–M4 · ${versionTag}` : '本站镜像直连 · M1–M4',
        isPrimary: true,
        fallbackUrl: '/api/kiki/download/macos-arm64',
        fallbackKind: 'github',
      },
      {
        platform: 'macos',
        label: 'Kiki 桌面版 (macOS Intel)',
        url: '/api/kiki/mirror/macos-x64',
        note: '本站镜像直连 · Intel x64',
        isPrimary: false,
        fallbackUrl: '/api/kiki/download/macos-x64',
        fallbackKind: 'github',
      },
    ],
    linux: [
      {
        platform: 'linux',
        label: 'Kiki 桌面版 (Linux x64 .deb)',
        url: '/api/kiki/mirror/linux-deb',
        note: versionTag ? `本站镜像直连 · Ubuntu/Debian · ${versionTag}` : '本站镜像直连 · Ubuntu / Debian',
        isPrimary: false,
        fallbackUrl: '/api/kiki/download/linux-deb',
        fallbackKind: 'github',
      },
    ],
  };

  const isKikiAsset = (d: PortalDownloadLink) => /\/api\/kiki\/(?:mirror|download)\/|\bkiki\b/i.test(`${d.url} ${d.label}`);
  const hasKikiInstaller = matched.some(isKikiAsset);

  const normalizeEntry = (d: PortalDownloadLink): ResolvedPortalDownload => {
    const kikiMatch = d.url.match(/\/api\/kiki\/(?:mirror|download)\/([a-z0-9.-]+)/i);
    if (kikiMatch) {
      const target = kikiMatch[1].toLowerCase();
      const rawNote = (d.note || '').trim();
      const upgradedNote =
        !rawNote || /^GitHub 最新版/i.test(rawNote)
          ? rawNote
            ? rawNote.replace(/^GitHub 最新版(自动同步)?/i, '本站镜像直连 · 免连 GitHub')
            : '本站镜像直连 · 免连 GitHub'
          : rawNote.includes('镜像')
            ? rawNote
            : `本站镜像直连 · ${rawNote}`;
      return {
        ...d,
        url: `/api/kiki/mirror/${target}`,
        note: upgradedNote,
        isPrimary: os !== 'linux' && target !== 'macos-x64',
        fallbackUrl: `/api/kiki/download/${target}`,
        fallbackKind: 'github',
      };
    }

    const isGitForWin =
      /gitforwindows\.org|git-scm\.com\/downloads\/win|npmmirror\.com.*git-for-windows/i.test(d.url) ||
      /\bgit\s+for\s+windows\b/i.test(d.label);
    if (isGitForWin) {
      return {
        ...d,
        url: GIT_FOR_WINDOWS_MIRROR_URL,
        isPrimary: false,
        fallbackUrl: GIT_FOR_WINDOWS_OFFICIAL_URL,
        fallbackKind: 'official',
      };
    }

    return {
      ...d,
      isPrimary: isKikiAsset(d) && os !== 'linux',
    };
  };

  const defaults = fallbackByOS[os];
  const annotated = matched.map(normalizeEntry);
  const links = matched.length === 0
    ? defaults
    : !hasKikiInstaller
      ? [...defaults.filter((d) => d.fallbackKind === 'github'), ...annotated]
      : annotated.sort((a, b) => Number(b.isPrimary) - Number(a.isPrimary));

  // A ready local download must also be available when an older portal config
  // lists only an external installer or omits one platform variant.
  const readyMissing = defaults.filter((d) => {
    const target = d.url.split('/').at(-1) ?? '';
    return d.fallbackKind === 'github' && specialTargets?.[target] !== undefined && !links.some((link) => link.url === d.url);
  });
  return [...readyMissing, ...links]
    .filter((d) => !specialWindows || d.fallbackKind !== 'official')
    .map((d) => {
      if (d.fallbackKind !== 'github') return d;
      const target = d.url.split('/').at(-1) ?? '';
      const note = specialTargets?.[target];
      return note === undefined ? d : { ...d, note, fallbackKind: 'github-public' };
    });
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
 * Operational client & harness access policy derived from live AxonHub `apiFormats` / `type`
 * and upstream channel risk-control boundaries:
 * - `['kiki']` (`kiki_only`): `gemini-4-*`, `claude-opus-5-5` (AGY high-risk-control pool; zero external harness/API)
 * - `['kiki', 'codex']` (`codex_harness`): `gpt-6.2-sol`, `gpt-6-luna` (Responses pool; Kiki + OpenAI Codex)
 * - `['kiki', 'other_harness']` (`other_harness`): `swe-2.1`, `k3.1-pro` (independent SWE/Kimi channels; Kiki + Claude Code/DSH/OpenCode, no batch API)
 * - `['kiki', 'other_harness', 'api']` (`api_allowed`): `deepseek-v4.1-flash` (commercial channel; Kiki + Other Harnesses + Open API)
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
      supportedSurfaces: [],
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
      supportedSurfaces: [],
      badgeKey: 'portal.accessPolicy.cloudMedia',
      shortLabelKey: 'portal.accessPolicy.cloudMediaShort',
    };
  }
  if (/deepseek/.test(joined)) {
    return {
      accessTier: 'api_allowed',
      supportedSurfaces: ['kiki', 'other_harness', 'api'],
      badgeKey: 'portal.accessPolicy.apiAllowed',
      shortLabelKey: 'portal.accessPolicy.apiAllowedShort',
    };
  }
  if (/(?:^|[\s,/])(?:gpt[-_]|codex[-_])|openai/.test(joined)) {
    return {
      accessTier: 'codex_harness',
      supportedSurfaces: ['kiki', 'codex'],
      badgeKey: 'portal.accessPolicy.codexHarness',
      shortLabelKey: 'portal.accessPolicy.codexHarnessShort',
    };
  }
  if (/(?:^|[\s,/])(?:swe[-_.]|devin\/swe[-_.]|k3(?:\.|[-_\s]|$)|kimi)/.test(joined)) {
    return {
      accessTier: 'other_harness',
      supportedSurfaces: ['kiki', 'other_harness'],
      badgeKey: 'portal.accessPolicy.otherHarness',
      shortLabelKey: 'portal.accessPolicy.otherHarnessShort',
    };
  }
  return {
    accessTier: 'kiki_only',
    supportedSurfaces: ['kiki'],
    badgeKey: 'portal.accessPolicy.kikiOnly',
    shortLabelKey: 'portal.accessPolicy.kikiOnlyShort',
  };
}

export function modelSupportsSurface(policy: ModelAccessPolicy, surface: PortalHarnessSurface): boolean {
  return policy.supportedSurfaces.includes(surface);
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

function matchWildcardChars(pattern: string[], text: string[]): boolean {
  let pi = 0;
  let ti = 0;
  let starIdx = -1;
  let matchIdx = 0;

  while (ti < text.length) {
    if (pi < pattern.length && (pattern[pi] === '?' || pattern[pi] === text[ti])) {
      pi += 1;
      ti += 1;
    } else if (pi < pattern.length && pattern[pi] === '*') {
      starIdx = pi;
      matchIdx = ti;
      pi += 1;
    } else if (starIdx !== -1) {
      pi = starIdx + 1;
      matchIdx += 1;
      ti = matchIdx;
    } else {
      return false;
    }
  }

  while (pi < pattern.length && pattern[pi] === '*') {
    pi += 1;
  }
  return pi === pattern.length;
}

function escapeRegexChar(ch: string): string {
  return ch.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function escapeCharClassChar(ch: string): string {
  return ch.replace(/[\]\\^-]/g, '\\$&');
}

/**
 * Mirrors Go `path.Match` for patterns containing `[...]` character classes
 * (`*` and `?` do not match `/`, character classes support `^` negation, `a-z`
 * ranges, and `\c` escapes; malformed patterns return false).
 */
function matchPathGlob(pattern: string, text: string): boolean {
  const chars = Array.from(pattern);
  let re = '^';
  let i = 0;

  while (i < chars.length) {
    const ch = chars[i];
    if (ch === '*') {
      re += '[^/]*';
      i += 1;
    } else if (ch === '?') {
      re += '[^/]';
      i += 1;
    } else if (ch === '\\') {
      if (i + 1 >= chars.length) return false;
      re += escapeRegexChar(chars[i + 1]);
      i += 2;
    } else if (ch === '[') {
      i += 1;
      if (i >= chars.length) return false;
      let negated = false;
      if (chars[i] === '^') {
        negated = true;
        i += 1;
      }
      let body = '';
      let count = 0;
      let closed = false;
      while (i < chars.length) {
        if (chars[i] === ']' && count > 0) {
          closed = true;
          i += 1;
          break;
        }
        let lo = chars[i];
        if (lo === '\\') {
          if (i + 1 >= chars.length) return false;
          lo = chars[i + 1];
          i += 2;
        } else {
          i += 1;
        }
        if (i + 1 < chars.length && chars[i] === '-' && chars[i + 1] !== ']') {
          i += 1; // skip '-'
          let hi = chars[i];
          if (hi === '\\') {
            if (i + 1 >= chars.length) return false;
            hi = chars[i + 1];
            i += 2;
          } else {
            i += 1;
          }
          if (lo.codePointAt(0)! > hi.codePointAt(0)!) return false;
          body += `${escapeCharClassChar(lo)}-${escapeCharClassChar(hi)}`;
        } else {
          body += escapeCharClassChar(lo);
        }
        count += 1;
      }
      if (!closed || count === 0) return false;
      re += `(?!\\/)[${negated ? '^' : ''}${body}]`;
    } else {
      re += escapeRegexChar(ch);
      i += 1;
    }
  }

  re += '$';
  try {
    return new RegExp(re).test(text);
  } catch {
    return false;
  }
}

/**
 * Mirrors backend `matchModelQuotaPattern`:
 * - case-insensitive exact match when no glob metacharacters (`*`, `?`, `[`)
 * - `*`/`?` glob matching where `*` matches any rune including `/`
 * - `[...]` character-class patterns fall back to Go `path.Match` semantics
 */
export function matchModelQuotaPattern(modelID: string, pattern: string): boolean {
  const lowerID = (modelID || '').trim().toLowerCase();
  const lowerPat = (pattern || '').trim().toLowerCase();
  if (!lowerID || !lowerPat) return false;
  if (!/[*?[]/.test(lowerPat)) {
    return lowerID === lowerPat;
  }
  if (lowerPat.includes('[')) {
    return matchPathGlob(lowerPat, lowerID);
  }
  return matchWildcardChars(Array.from(lowerPat), Array.from(lowerID));
}

export function matchesModelQuotaPatterns(modelID: string, patterns: string[] = []): boolean {
  for (const pat of patterns) {
    if (matchModelQuotaPattern(modelID, pat)) return true;
  }
  return false;
}

export interface PersonalQuotaDimension {
  kind: 'tokens' | 'requests' | 'cost';
  used: number;
  limit: number;
  ratio: number;
  exhausted: boolean;
  warning: boolean;
}

export function getPersonalQuotaDimensions(quota: PortalPersonalModelQuota): PersonalQuotaDimension[] {
  const dims: PersonalQuotaDimension[] = [];

  if (quota.totalTokens != null && Number.isFinite(quota.totalTokens) && quota.totalTokens > 0) {
    const used = Math.max(0, Number.isFinite(quota.usedTokens) ? quota.usedTokens : 0);
    const ratio = used / quota.totalTokens;
    dims.push({
      kind: 'tokens',
      used,
      limit: quota.totalTokens,
      ratio,
      exhausted: used >= quota.totalTokens,
      warning: used < quota.totalTokens && ratio >= 0.8,
    });
  }

  if (quota.requests != null && Number.isFinite(quota.requests) && quota.requests > 0) {
    const used = Math.max(0, Number.isFinite(quota.usedRequests) ? quota.usedRequests : 0);
    const ratio = used / quota.requests;
    dims.push({
      kind: 'requests',
      used,
      limit: quota.requests,
      ratio,
      exhausted: used >= quota.requests,
      warning: used < quota.requests && ratio >= 0.8,
    });
  }

  if (quota.cost != null && quota.cost.trim() !== '') {
    const limit = Number(quota.cost);
    if (Number.isFinite(limit) && limit >= 0) {
      const usedRaw = Number(quota.usedCost || 0);
      const used = Number.isFinite(usedRaw) ? Math.max(0, usedRaw) : 0;
      const ratio = limit > 0 ? used / limit : used > 0 ? 1 : 0;
      dims.push({
        kind: 'cost',
        used,
        limit,
        ratio,
        exhausted: limit === 0 ? used >= 0 : used >= limit,
        warning: limit > 0 && used < limit && ratio >= 0.8,
      });
    }
  }

  return dims;
}

function isDisplayablePersonalQuota(quota: PortalPersonalModelQuota): boolean {
  if (!quota || quota.mode === 'shadow') return false;
  if (!Array.isArray(quota.modelIDs) || quota.modelIDs.length === 0) return false;
  return getPersonalQuotaDimensions(quota).length > 0;
}

function matchesPersonalQuotaModel(modelID: string, quota: PortalPersonalModelQuota): boolean {
  if (!matchesModelQuotaPatterns(modelID, quota.modelIDs)) return false;
  const excluded = quota.excludedModelIDs ?? [];
  if (excluded.length > 0 && matchesModelQuotaPatterns(modelID, excluded)) {
    return false;
  }
  return true;
}

export function matchPersonalQuotasForModel(
  modelID: string,
  quotas: PortalPersonalModelQuota[] = []
): PortalPersonalModelQuota[] {
  if (!modelID || !quotas.length) return [];
  return quotas.filter((q) => isDisplayablePersonalQuota(q) && matchesPersonalQuotaModel(modelID, q));
}

export function matchPersonalQuotasForSeries(
  seriesModels: string[] = [],
  quotas: PortalPersonalModelQuota[] = []
): PortalPersonalModelQuota[] {
  if (!seriesModels.length || !quotas.length) return [];
  return quotas.filter(
    (q) => isDisplayablePersonalQuota(q) && seriesModels.some((mid) => matchesPersonalQuotaModel(mid, q))
  );
}

/**
 * Formats large token / count numbers cleanly for compact quota bars
 * (e.g. 50_000_000 -> "50M", 18_500_000 -> "18.5M", 52_100_000 -> "52.1M").
 */
export function formatQuotaCompactNumber(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '0';
  const trimTrailingZero = (num: number, digits: number) => num.toFixed(digits).replace(/\.0+$/, '').replace(/(\.\d*[1-9])0+$/, '$1');
  if (value >= 1_000_000_000) {
    return `${trimTrailingZero(value / 1_000_000_000, value >= 10_000_000_000 ? 1 : 2)}B`;
  }
  if (value >= 1_000_000) {
    return `${trimTrailingZero(value / 1_000_000, value >= 100_000_000 ? 0 : 1)}M`;
  }
  if (value >= 1_000) {
    return `${trimTrailingZero(value / 1_000, value >= 100_000 ? 0 : 1)}K`;
  }
  return Math.round(value).toLocaleString('en-US');
}

function formatLocalMonthDayTime(date: Date, locale: string, timeZone?: string): string {
  const parts = new Intl.DateTimeFormat(locale, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
    timeZone,
  }).formatToParts(date);
  const pick = (type: string) => parts.find((p) => p.type === type)?.value ?? '';
  const hour = pick('hour') === '24' ? '00' : pick('hour');
  return `${pick('month')}-${pick('day')} ${hour}:${pick('minute')}`;
}

function formatLocalWeekdayTime(date: Date, locale: string, timeZone?: string): string {
  const parts = new Intl.DateTimeFormat(locale, {
    weekday: 'short',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
    timeZone,
  }).formatToParts(date);
  const pick = (type: string) => parts.find((p) => p.type === type)?.value ?? '';
  const hour = pick('hour') === '24' ? '00' : pick('hour');
  return `${pick('weekday')} ${hour}:${pick('minute')}`;
}

/**
 * Formats the personal model quota reset schedule for Portal Models display.
 */
export function formatPersonalQuotaResetLabel(
  quota: Pick<PortalPersonalModelQuota, 'periodType' | 'periodUnit' | 'periodValue' | 'resetAt'>,
  nowMs: number,
  language: string,
  t: TFunction,
  timeZone?: string
): string {
  const locale = localeForQuotaLanguage(language);

  if (quota.periodType === 'calendar_duration' && quota.resetAt) {
    const resetMs = Date.parse(quota.resetAt);
    if (!Number.isNaN(resetMs)) {
      const date = new Date(resetMs);
      const exactTime =
        quota.periodUnit === 'week'
          ? formatLocalWeekdayTime(date, locale, timeZone)
          : formatLocalMonthDayTime(date, locale, timeZone);
      const base = t('portal.personalQuota.resetsAt', { time: exactTime });
      if (resetMs <= nowMs) {
        return `${base} · ${t('quotas.time.dueNow')}`;
      }
      const relative = formatRelativeReset(quota.resetAt, nowMs, t);
      return relative ? `${base} · ${t('portal.personalQuota.resetsIn', { duration: relative })}` : base;
    }
  }

  if (quota.periodType === 'past_duration') {
    const value = quota.periodValue && quota.periodValue > 0 ? quota.periodValue : 1;
    const unitKeyMap: Record<string, string> = {
      minute: 'portal.personalQuota.unitMinute',
      hour: 'portal.personalQuota.unitHour',
      day: 'portal.personalQuota.unitDay',
    };
    const unit = unitKeyMap[quota.periodUnit] ? t(unitKeyMap[quota.periodUnit]) : quota.periodUnit;
    return t('portal.personalQuota.rollingWindow', { value, unit });
  }

  if (quota.periodType === 'calendar_duration') {
    const unitKeyMap: Record<string, string> = {
      day: 'portal.personalQuota.calendarDay',
      week: 'portal.personalQuota.calendarWeek',
      month: 'portal.personalQuota.calendarMonth',
    };
    if (unitKeyMap[quota.periodUnit]) {
      return t(unitKeyMap[quota.periodUnit]);
    }
  }

  return t('portal.personalQuota.allTime');
}

/**
 * Formats active temporary boost expiry notice; returns null when absent or expired.
 */
export function formatPersonalQuotaBoostLabel(
  boostExpiresAt: string | null | undefined,
  nowMs: number,
  language: string,
  t: TFunction,
  timeZone?: string
): string | null {
  if (!boostExpiresAt) return null;
  const expiresMs = Date.parse(boostExpiresAt);
  if (Number.isNaN(expiresMs) || expiresMs <= nowMs) return null;
  const locale = localeForQuotaLanguage(language);
  const time = formatLocalMonthDayTime(new Date(expiresMs), locale, timeZone);
  return t('portal.personalQuota.boostUntil', { time });
}
