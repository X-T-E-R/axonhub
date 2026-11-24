import type { PortalDownloadLink, PortalQuotaWindow } from './data';
import type { ChannelQuotaWindow } from '@/features/channels/data/schema';

export type PortalOSTarget = 'windows' | 'macos' | 'linux';

export const DEFAULT_PORTAL_WEB_ORIGIN = 'https://kiki.zjuam.art';
export const DEFAULT_GATEWAY_DATA_ORIGIN = 'https://api.zjuam.art';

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
 * Returns empty string when no live subscription URL is available so placeholder commands
 * are never advertised for copying.
 */
export function buildOSInstallCommand(os: PortalOSTarget, subscriptionURL: string, cliCommand: string): string {
  if (!subscriptionURL) return '';
  if (os === 'linux') {
    return `curl -fsSL ${DEFAULT_PORTAL_WEB_ORIGIN}/install.sh | bash -s -- --apply "${subscriptionURL}"`;
  }
  return cliCommand || `kiki space subscribe "${subscriptionURL}"`;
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
 * Formats file byte size into a compact human-readable KB/MB string.
 */
export function formatSkillSize(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  if (bytes < 1024) return `${bytes} B`;
  const kb = bytes / 1024;
  if (kb < 1024) return `${kb.toFixed(kb >= 100 ? 0 : 1)} KB`;
  return `${(kb / 1024).toFixed(2)} MB`;
}
