import { getTokenFromStorage } from '@/stores/authStore';
import type { PortalFeedbackRecord } from './feedback-dialog';

export type AdminUsagePeriod = 'today' | 'yesterday' | '2d' | '7d' | '30d' | 'all';
export type AdminUsageBucket = 'portal_member' | 'external_raw' | 'self_raw';
export type AdminUsageKind = 'portal_user' | 'raw_key';
export type AdminUsageMetric = 'totalTokens' | 'outputTokens' | 'requests';
export type AdminUsageSortKey = 'totalTokens' | 'outputTokens' | 'requests' | 'lastActiveAt';
export type AdminUsageGroupFilter = 'all' | 'portal' | 'ren-group' | 'cao-group' | 'external_raw' | 'inactive_portal';

export interface AdminUsageWindow {
  period: AdminUsagePeriod;
  timezone: string;
  startAt?: string;
  endAt: string;
  dailyRangeDays: number;
}

export interface AdminUsageModelRow {
  modelId: string;
  requests: number;
  uncachedInputTokens: number;
  cachedInputTokens: number;
  outputTokens: number;
  totalTokens: number;
  cacheHitRate: number;
  cost?: number;
}

export interface AdminUsageItem {
  id: string;
  kind: AdminUsageKind;
  defaultBucket: AdminUsageBucket;
  displayName: string;
  subtitle: string;
  cohort?: string;
  groupLabel: string;
  status: string;
  keyId?: number;
  userId?: number;
  keyCount: number;
  requests: number;
  uncachedInputTokens: number;
  cachedInputTokens: number;
  outputTokens: number;
  totalTokens: number;
  cacheHitRate: number;
  cost?: number;
  lastActiveAt?: string;
  models: AdminUsageModelRow[];
}

export interface AdminUsageDailyPoint {
  date: string;
  portalRequests: number;
  portalTokens: number;
  portalOutputTokens: number;
  externalRawRequests: number;
  externalRawTokens: number;
  externalRawOutputTokens: number;
  selfRawRequests: number;
  selfRawTokens: number;
  selfRawOutputTokens: number;
}

export interface AdminUsageRawKeyDailyPoint {
  date: string;
  keyId: number;
  requests: number;
  outputTokens: number;
  totalTokens: number;
}

export interface AdminUsageResponse {
  window: AdminUsageWindow;
  membersAndKeys: AdminUsageItem[];
  dailySeries: AdminUsageDailyPoint[];
  rawKeyDaily: AdminUsageRawKeyDailyPoint[];
  modelTotals: AdminUsageModelRow[];
}

export interface SelfKeyOverrides {
  /** Key IDs explicitly marked as self-use (excluded when toggle is ON). */
  addedSelfKeyIds: number[];
  /** Key IDs explicitly removed from default self-use (shown as external comparison). */
  removedSelfKeyIds: number[];
}

const SELF_KEY_OVERRIDES_STORAGE_KEY = 'axonhub_portal_admin_self_key_overrides_v1';
const EXCLUDE_SELF_PREF_STORAGE_KEY = 'axonhub_portal_admin_exclude_self_v1';

export function loadSelfKeyOverrides(): SelfKeyOverrides {
  try {
    const raw = localStorage.getItem(SELF_KEY_OVERRIDES_STORAGE_KEY);
    if (!raw) return { addedSelfKeyIds: [], removedSelfKeyIds: [] };
    const parsed = JSON.parse(raw) as Partial<SelfKeyOverrides>;
    const toNumArr = (arr: unknown) =>
      Array.isArray(arr) ? Array.from(new Set(arr.map(Number).filter((n) => Number.isInteger(n) && n > 0))) : [];
    return {
      addedSelfKeyIds: toNumArr(parsed.addedSelfKeyIds),
      removedSelfKeyIds: toNumArr(parsed.removedSelfKeyIds),
    };
  } catch {
    return { addedSelfKeyIds: [], removedSelfKeyIds: [] };
  }
}

export function saveSelfKeyOverrides(overrides: SelfKeyOverrides): void {
  try {
    localStorage.setItem(SELF_KEY_OVERRIDES_STORAGE_KEY, JSON.stringify(overrides));
  } catch {
    // Ignore storage quota or private-mode failures.
  }
}

export function loadExcludeSelfPref(): boolean {
  try {
    const raw = localStorage.getItem(EXCLUDE_SELF_PREF_STORAGE_KEY);
    if (raw === 'false') return false;
    return true;
  } catch {
    return true;
  }
}

export function saveExcludeSelfPref(exclude: boolean): void {
  try {
    localStorage.setItem(EXCLUDE_SELF_PREF_STORAGE_KEY, exclude ? 'true' : 'false');
  } catch {
    // Ignore storage errors.
  }
}

export function resolveEffectiveBucket(item: AdminUsageItem, overrides: SelfKeyOverrides): AdminUsageBucket {
  if (item.kind !== 'raw_key' || !item.keyId) {
    return item.defaultBucket;
  }
  if (overrides.addedSelfKeyIds.includes(item.keyId)) {
    return 'self_raw';
  }
  if (overrides.removedSelfKeyIds.includes(item.keyId)) {
    return 'external_raw';
  }
  return item.defaultBucket;
}

export function toggleRawKeySelfOverride(
  item: AdminUsageItem,
  overrides: SelfKeyOverrides
): SelfKeyOverrides {
  if (item.kind !== 'raw_key' || !item.keyId) return overrides;
  const keyId = item.keyId;
  const currentlySelf = resolveEffectiveBucket(item, overrides) === 'self_raw';
  const nextAdded = overrides.addedSelfKeyIds.filter((id) => id !== keyId);
  const nextRemoved = overrides.removedSelfKeyIds.filter((id) => id !== keyId);

  if (currentlySelf) {
    // Move to external_raw
    if (item.defaultBucket === 'self_raw') {
      nextRemoved.push(keyId);
    }
  } else {
    // Move to self_raw
    if (item.defaultBucket !== 'self_raw') {
      nextAdded.push(keyId);
    }
  }
  return { addedSelfKeyIds: nextAdded, removedSelfKeyIds: nextRemoved };
}

export function computeEffectiveDailySeries(
  dailySeries: AdminUsageDailyPoint[],
  rawKeyDaily: AdminUsageRawKeyDailyPoint[],
  items: AdminUsageItem[],
  overrides: SelfKeyOverrides
): AdminUsageDailyPoint[] {
  if (!overrides.addedSelfKeyIds.length && !overrides.removedSelfKeyIds.length) {
    return dailySeries;
  }
  const itemByKeyId = new Map<number, AdminUsageItem>();
  for (const item of items) {
    if (item.kind === 'raw_key' && item.keyId) {
      itemByKeyId.set(item.keyId, item);
    }
  }

  const byDate = new Map<string, AdminUsageDailyPoint>();
  const cloned = dailySeries.map((pt) => {
    const copy = { ...pt };
    byDate.set(copy.date, copy);
    return copy;
  });

  for (const delta of rawKeyDaily) {
    const item = itemByKeyId.get(delta.keyId);
    if (!item) continue;
    const eff = resolveEffectiveBucket(item, overrides);
    if (eff === item.defaultBucket) continue;
    const pt = byDate.get(delta.date);
    if (!pt) continue;

    if (item.defaultBucket === 'self_raw' && eff === 'external_raw') {
      pt.selfRawRequests = Math.max(0, pt.selfRawRequests - delta.requests);
      pt.selfRawTokens = Math.max(0, pt.selfRawTokens - delta.totalTokens);
      pt.selfRawOutputTokens = Math.max(0, pt.selfRawOutputTokens - delta.outputTokens);
      pt.externalRawRequests += delta.requests;
      pt.externalRawTokens += delta.totalTokens;
      pt.externalRawOutputTokens += delta.outputTokens;
    } else if (item.defaultBucket === 'external_raw' && eff === 'self_raw') {
      pt.externalRawRequests = Math.max(0, pt.externalRawRequests - delta.requests);
      pt.externalRawTokens = Math.max(0, pt.externalRawTokens - delta.totalTokens);
      pt.externalRawOutputTokens = Math.max(0, pt.externalRawOutputTokens - delta.outputTokens);
      pt.selfRawRequests += delta.requests;
      pt.selfRawTokens += delta.totalTokens;
      pt.selfRawOutputTokens += delta.outputTokens;
    }
  }
  return cloned;
}

export interface UsageBucketTotals {
  requests: number;
  uncachedInputTokens: number;
  cachedInputTokens: number;
  outputTokens: number;
  totalTokens: number;
  cacheHitRate: number;
}

export interface AdminUsageSummary {
  total: UsageBucketTotals;
  portal: UsageBucketTotals;
  externalRaw: UsageBucketTotals;
  selfRaw: UsageBucketTotals;
  registeredPortalMembers: number;
  activePortalMembers: number;
  inactivePortalMembers: number;
  excludedSelfKeyCount: number;
  excludedSelfTokens: number;
}

function emptyBucketTotals(): UsageBucketTotals {
  return {
    requests: 0,
    uncachedInputTokens: 0,
    cachedInputTokens: 0,
    outputTokens: 0,
    totalTokens: 0,
    cacheHitRate: 0,
  };
}

function addItemToTotals(target: UsageBucketTotals, item: AdminUsageItem): void {
  target.requests += item.requests;
  target.uncachedInputTokens += item.uncachedInputTokens;
  target.cachedInputTokens += item.cachedInputTokens;
  target.outputTokens += item.outputTokens;
  target.totalTokens += item.totalTokens;
}

function finalizeBucketTotals(target: UsageBucketTotals): void {
  const promptTotal = target.uncachedInputTokens + target.cachedInputTokens;
  target.cacheHitRate = promptTotal > 0 ? Math.min(1, target.cachedInputTokens / promptTotal) : 0;
}

export function computeUsageSummary(
  items: AdminUsageItem[],
  overrides: SelfKeyOverrides,
  excludeSelfKeys: boolean
): AdminUsageSummary {
  const total = emptyBucketTotals();
  const portal = emptyBucketTotals();
  const externalRaw = emptyBucketTotals();
  const selfRaw = emptyBucketTotals();
  let registeredPortalMembers = 0;
  let activePortalMembers = 0;
  let excludedSelfKeyCount = 0;
  let excludedSelfTokens = 0;

  for (const item of items) {
    const bucket = resolveEffectiveBucket(item, overrides);
    if (item.kind === 'portal_user') {
      if (item.status === 'activated') {
        registeredPortalMembers++;
        if (item.requests > 0) activePortalMembers++;
      }
      addItemToTotals(portal, item);
      addItemToTotals(total, item);
    } else if (bucket === 'self_raw') {
      addItemToTotals(selfRaw, item);
      excludedSelfKeyCount++;
      excludedSelfTokens += item.totalTokens;
      if (!excludeSelfKeys) {
        addItemToTotals(total, item);
      }
    } else {
      addItemToTotals(externalRaw, item);
      addItemToTotals(total, item);
    }
  }

  finalizeBucketTotals(total);
  finalizeBucketTotals(portal);
  finalizeBucketTotals(externalRaw);
  finalizeBucketTotals(selfRaw);

  return {
    total,
    portal,
    externalRaw,
    selfRaw,
    registeredPortalMembers,
    activePortalMembers,
    inactivePortalMembers: Math.max(0, registeredPortalMembers - activePortalMembers),
    excludedSelfKeyCount,
    excludedSelfTokens,
  };
}

export function computeModelLeaderboard(items: AdminUsageItem[]): AdminUsageModelRow[] {
  const byModel = new Map<string, AdminUsageModelRow>();
  for (const item of items) {
    for (const m of item.models) {
      const existing = byModel.get(m.modelId);
      if (existing) {
        existing.requests += m.requests;
        existing.uncachedInputTokens += m.uncachedInputTokens;
        existing.cachedInputTokens += m.cachedInputTokens;
        existing.outputTokens += m.outputTokens;
        existing.totalTokens += m.totalTokens;
      } else {
        byModel.set(m.modelId, { ...m });
      }
    }
  }
  const list = Array.from(byModel.values());
  for (const row of list) {
    const promptTotal = row.uncachedInputTokens + row.cachedInputTokens;
    row.cacheHitRate = promptTotal > 0 ? Math.min(1, row.cachedInputTokens / promptTotal) : 0;
  }
  list.sort((a, b) => b.totalTokens - a.totalTokens || b.outputTokens - a.outputTokens || a.modelId.localeCompare(b.modelId));
  return list;
}

export function formatCompactTokens(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '0';
  const abs = Math.abs(value);
  if (abs >= 1_000_000_000) return `${(value / 1_000_000_000).toFixed(abs >= 10_000_000_000 ? 1 : 2)}B`;
  if (abs >= 1_000_000) return `${(value / 1_000_000).toFixed(abs >= 100_000_000 ? 0 : 1)}M`;
  if (abs >= 1_000) return `${(value / 1_000).toFixed(abs >= 100_000 ? 0 : 1)}K`;
  return Math.round(value).toLocaleString();
}

export function formatCompactCount(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '0';
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`;
  if (value >= 10_000) return `${(value / 1_000).toFixed(1)}K`;
  return Math.round(value).toLocaleString();
}

export function formatCacheRate(rate: number): string {
  if (!Number.isFinite(rate) || rate <= 0) return '0%';
  return `${(rate * 100).toFixed(rate >= 0.995 ? 0 : 1)}%`;
}

export function formatRelativeActive(iso: string | undefined, locale: string, neverLabel: string): string {
  if (!iso) return neverLabel;
  const ts = Date.parse(iso);
  if (Number.isNaN(ts)) return neverLabel;
  const diffSec = Math.round((ts - Date.now()) / 1000);
  const absSec = Math.abs(diffSec);
  const rtf = new Intl.RelativeTimeFormat(locale.startsWith('zh') ? 'zh-CN' : 'en-US', { numeric: 'auto' });
  if (absSec < 60) return rtf.format(Math.sign(diffSec) * Math.max(1, absSec), 'second');
  const diffMin = Math.round(diffSec / 60);
  if (Math.abs(diffMin) < 60) return rtf.format(diffMin, 'minute');
  const diffHour = Math.round(diffSec / 3600);
  if (Math.abs(diffHour) < 24) return rtf.format(diffHour, 'hour');
  const diffDay = Math.round(diffSec / 86400);
  if (Math.abs(diffDay) < 30) return rtf.format(diffDay, 'day');
  const diffMonth = Math.round(diffDay / 30);
  return rtf.format(diffMonth, 'month');
}

export async function fetchAdminPortalUsageStats(period: AdminUsagePeriod): Promise<AdminUsageResponse> {
  const qs = new URLSearchParams({ period });
  const response = await fetch(`/admin/portal/usage-stats?${qs.toString()}`, {
    method: 'GET',
    headers: { Authorization: `Bearer ${getTokenFromStorage()}` },
    cache: 'no-store',
  });
  const body = (await response.json().catch(() => ({}))) as Partial<AdminUsageResponse> & {
    error?: { message?: string };
  };
  if (!response.ok) {
    throw new Error(body.error?.message || `HTTP ${response.status}`);
  }
  return {
    window: body.window as AdminUsageWindow,
    membersAndKeys: Array.isArray(body.membersAndKeys) ? body.membersAndKeys : [],
    dailySeries: Array.isArray(body.dailySeries) ? body.dailySeries : [],
    rawKeyDaily: Array.isArray(body.rawKeyDaily) ? body.rawKeyDaily : [],
    modelTotals: Array.isArray(body.modelTotals) ? body.modelTotals : [],
  };
}

export async function fetchAdminPortalFeedback(status: '' | 'open' | 'resolved' = ''): Promise<PortalFeedbackRecord[]> {
  const qs = new URLSearchParams({ limit: '200' });
  if (status) qs.set('status', status);
  const response = await fetch(`/admin/portal/feedback?${qs.toString()}`, {
    method: 'GET',
    headers: { Authorization: `Bearer ${getTokenFromStorage()}` },
    cache: 'no-store',
  });
  const body = (await response.json().catch(() => ({}))) as {
    items?: PortalFeedbackRecord[];
    error?: { message?: string };
  };
  if (!response.ok) {
    throw new Error(body.error?.message || `HTTP ${response.status}`);
  }
  return Array.isArray(body.items) ? body.items : [];
}

export async function patchAdminPortalFeedback(
  id: string,
  payload: { status?: 'open' | 'resolved'; adminReply?: string }
): Promise<PortalFeedbackRecord> {
  const response = await fetch(`/admin/portal/feedback/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${getTokenFromStorage()}`,
    },
    body: JSON.stringify(payload),
    cache: 'no-store',
  });
  const body = (await response.json().catch(() => ({}))) as {
    item?: PortalFeedbackRecord;
    error?: { message?: string };
  };
  if (!response.ok || !body.item) {
    throw new Error(body.error?.message || `HTTP ${response.status}`);
  }
  return body.item;
}
