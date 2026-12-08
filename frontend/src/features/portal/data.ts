import { useQuery } from '@tanstack/react-query';
import { GraphQLRequestError } from '@/gql/graphql';
import { useAuthStore, getTokenFromStorage } from '@/stores/authStore';

export interface PortalIdentity {
  id: number;
  email: string;
  firstName: string;
  lastName: string;
  preferLanguage: string;
  accessMode: 'legacy' | 'portal';
  avatar: string;
  hasPassword: boolean;
  cohort: string;
}

export interface PortalGroup {
  id: number;
  name: string;
  callable: boolean;
  member: boolean;
}

export interface PortalDocument {
  slug: string;
  title: string;
  markdown: string;
  published: boolean;
  pinned: boolean;
  order: number;
}

export interface PortalModelSeriesRule {
  slug: string;
  title: string;
  subtitle: string;
  badge: string;
  modelPatterns: string[];
  whenToUse: string;
  expectedQuota: string;
  statusOverride: string;
  published: boolean;
  order: number;
}

export interface PortalDownloadLink {
  platform: string;
  label: string;
  url: string;
  note: string;
}

export interface PortalOnboardingStep {
  title: string;
  description: string;
  code: string;
}

export interface PortalOnboardingSettings {
  heroTitle: string;
  heroSubtitle: string;
  downloads: PortalDownloadLink[];
  quickstartSteps: PortalOnboardingStep[];
  wechatSteps: PortalOnboardingStep[];
  skillsHint: string;
}

export interface PortalContent {
  announcements: PortalDocument[];
  guides: PortalDocument[];
  modelSeries: PortalModelSeriesRule[];
  autoIncludeUnmatchedModels: boolean;
  onboarding: PortalOnboardingSettings;
}

export interface PortalSubscriptionView {
  subscriptionURL: string;
  kikiSchemeURL: string;
  cliCommand: string;
  maskedKey: string;
  keyID: number;
  cohort: string;
  updatedAt: string;
}

export interface PortalQuotaWindow {
  key: string;
  label: string;
  usageRatio: number;
  remainingPercent: number;
  resetAt: string | null;
}

export interface PortalSeriesQuota {
  slug: string;
  title: string;
  subtitle: string;
  badge: string;
  models: string[];
  apiFormats?: string[];
  whenToUse: string;
  expectedQuota: string;
  availability: 'abundant' | 'healthy' | 'limited' | 'maintenance' | 'unavailable' | 'unknown' | string;
  autoDiscovered: boolean;
  windows: PortalQuotaWindow[];
  nextResetAt: string | null;
  updatedAt: string | null;
}

export interface PortalSkillItem {
  slug: string;
  name: string;
  category: string;
  summary: string;
  tags: string[];
  version: string;
  sha256: string;
  sizeBytes: number;
  downloadURL: string;
  aiInstallPrompt: string;
}

export interface PortalQuota {
  profileName: string;
  active: boolean;
  requests: number | null;
  totalTokens: number | null;
  cost: string | null;
  usedRequests: number;
  usedTokens: number;
  usedCost: string;
  start: string | null;
  end: string | null;
}

export interface PortalPersonalModelQuota {
  keyID: number;
  keyName: string;
  label: string;
  mode: string;
  modelIDs: string[];
  excludedModelIDs?: string[];
  requests: number | null;
  totalTokens: number | null;
  cost: string | null;
  usedRequests: number;
  usedTokens: number;
  usedCost: string;
  periodType: 'all_time' | 'past_duration' | 'calendar_duration' | string;
  periodUnit: 'day' | 'week' | 'month' | 'minute' | 'hour' | '' | string;
  periodValue: number | null;
  windowStart: string | null;
  resetAt: string | null;
  boostExpiresAt: string | null;
}

export interface PortalKey {
  id: number;
  projectID: number;
  name: string;
  maskedKey: string;
  status: 'enabled' | 'disabled' | 'archived';
  modelIDs: string[];
  allowedIPs: string[];
  createdAt: string;
  quotas: PortalQuota[];
}

export interface PortalKeyInput {
  name: string;
  modelIDs: string[];
  allowedIPs: string[];
}

export interface PortalModel {
  id: string;
  name: string;
  type: string;
  developer: string;
  icon: string;
  remark: string | null;
  vision: boolean;
  toolCall: boolean;
  reasoning: boolean;
  contextLength: number | null;
  maxOutputTokens: number | null;
  inputPrice: number | null;
  outputPrice: number | null;
  apiFormats: string[];
}

export interface PortalModelChannel {
  id: string;
  name: string;
  models: PortalModel[];
}

export interface ModelUsage {
  modelID: string;
  usageCount: number;
  inputTokens: number;
  outputTokens: number;
  cachedTokens: number;
  totalTokens: number;
  pricedCount: number;
  cost: number | null;
}

export interface PortalRequest {
  id: number;
  createdAt: string;
  status: string;
  modelID: string;
  usageReported: boolean;
  totalTokens: number | null;
  cost: number | null;
}

export interface PortalDashboard {
  requests: number;
  successfulRequests: number;
  usageCount: number;
  inputTokens: number;
  outputTokens: number;
  cachedTokens: number;
  totalTokens: number;
  pricedCount: number;
  cost: number | null;
  models: ModelUsage[];
  days: { day: string; totalTokens: number }[];
  recentRequests: PortalRequest[];
}

export async function portalRequest<T>(query: string, variables?: Record<string, unknown>): Promise<T> {
  const response = await fetch('/portal/graphql', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${getTokenFromStorage()}` },
    body: JSON.stringify({ query, variables }),
    cache: 'no-store',
  });
  if (response.status === 401) throw new GraphQLRequestError('Session expired', { status: 401, isAuthError: true });
  const body = await response.json();
  if (!response.ok || body.errors?.length)
    throw new GraphQLRequestError(body.errors?.[0]?.message || 'Unable to load portal data', { status: response.status });
  return body.data as T;
}

export interface KikiLatestRelease {
  tag: string;
  version: string;
  prerelease: boolean;
  publishedAt: string;
  releaseUrl: string;
  assets: Record<string, string>;
  specialEdition?: boolean;
  editionLabel?: string;
  specialTargets?: Record<string, string>;
}

export async function fetchPublicSkillsIndex(): Promise<PortalSkillItem[]> {
  const response = await fetch('/api/skills/index.json', { cache: 'no-store' });
  if (!response.ok) {
    throw new Error(`HTTP ${response.status}`);
  }
  const data = (await response.json()) as { skills?: PortalSkillItem[] };
  return Array.isArray(data?.skills) ? data.skills : [];
}

export async function fetchLatestKikiRelease(): Promise<KikiLatestRelease | null> {
  try {
    const response = await fetch('/api/kiki/latest-release', { cache: 'no-store' });
    if (!response.ok) return null;
    const data = (await response.json()) as Partial<KikiLatestRelease>;
    if (!data || (!data.version && !data.tag && !data.assets)) return null;
    return {
      tag: data.tag || '',
      version: data.version || data.tag || '',
      prerelease: Boolean(data.prerelease),
      publishedAt: data.publishedAt || '',
      releaseUrl: data.releaseUrl || 'https://github.com/X-T-E-R/kiki/releases',
      assets: data.assets && typeof data.assets === 'object' ? data.assets : {},
      specialEdition: data.specialEdition === true,
      editionLabel: data.editionLabel,
      specialTargets: data.specialTargets,
    };
  } catch {
    return null;
  }
}

export const IDENTITY_QUERY = `query PortalIdentity { me { id email firstName lastName preferLanguage accessMode avatar hasPassword cohort } }`;
export const KEY_FIELDS = `id projectID name maskedKey status modelIDs allowedIPs createdAt quotas { profileName active requests totalTokens cost usedRequests usedTokens usedCost start end }`;
export const MODEL_FIELDS = `id name type developer icon remark vision toolCall reasoning contextLength maxOutputTokens inputPrice outputPrice apiFormats`;
export const DOCUMENT_FIELDS = `slug title markdown published pinned order`;
export const MODEL_SERIES_FIELDS = `slug title subtitle badge modelPatterns whenToUse expectedQuota statusOverride published order`;
export const ONBOARDING_FIELDS = `heroTitle heroSubtitle downloads { platform label url note } quickstartSteps { title description code } wechatSteps { title description code } skillsHint`;
export const SUBSCRIPTION_FIELDS = `subscriptionURL kikiSchemeURL cliCommand maskedKey keyID cohort updatedAt`;
export const POOL_QUOTA_FIELDS = `slug title subtitle badge models whenToUse expectedQuota availability autoDiscovered windows { key label usageRatio remainingPercent resetAt } nextResetAt updatedAt`;
export const PERSONAL_MODEL_QUOTA_FIELDS = `keyID keyName label mode modelIDs excludedModelIDs requests totalTokens cost usedRequests usedTokens usedCost periodType periodUnit periodValue windowStart resetAt boostExpiresAt`;
export const SKILL_FIELDS = `slug name category summary tags version sha256 sizeBytes downloadURL aiInstallPrompt`;

export function usePortalQuery<T>(name: string, query: string, variables: Record<string, unknown> = {}, enabled = true) {
  const userID = useAuthStore((s) => s.auth.user?.id);
  return useQuery({
    queryKey: ['portal', userID, name, variables],
    queryFn: () => portalRequest<T>(query, variables),
    enabled,
    retry: false,
    staleTime: 0,
  });
}

export function usePortalCurrency() {
  return usePortalQuery<{ currencyCode: string }>('currency', 'query PortalCurrency { currencyCode }').data?.currencyCode;
}

export const GROUPS_QUERY = `query PortalGroups { groups { id name callable member } }`;
export const KEYS_QUERY = `query PortalKeys($projectID: Int, $first: Int!, $after: Int) { keys(projectID: $projectID, first: $first, after: $after) { items { ${KEY_FIELDS} } totalCount nextCursor } }`;
export const MODELS_QUERY = `query PortalModels($projectID: Int!, $keyID: Int, $search: String, $type: String) { models(projectID: $projectID, keyID: $keyID, search: $search, type: $type) { ${MODEL_FIELDS} } }`;
export const MODEL_CHANNELS_QUERY = `query PortalModelChannels($projectID: Int!, $keyID: Int, $search: String, $type: String) { modelChannels(projectID: $projectID, keyID: $keyID, search: $search, type: $type) { id name models { ${MODEL_FIELDS} } } }`;
export const CONTENT_QUERY = `query PortalContent { content { announcements { ${DOCUMENT_FIELDS} } guides { ${DOCUMENT_FIELDS} } modelSeries { ${MODEL_SERIES_FIELDS} } autoIncludeUnmatchedModels onboarding { ${ONBOARDING_FIELDS} } } }`;
export const SUBSCRIPTION_QUERY = `query PortalSubscription($projectID: Int!) { subscription(projectID: $projectID) { ${SUBSCRIPTION_FIELDS} } }`;
export const ROTATE_SUBSCRIPTION_MUTATION = `mutation RotatePortalSubscription($projectID: Int!, $rotateKey: Boolean!) { rotateSubscription(projectID: $projectID, rotateKey: $rotateKey) { ${SUBSCRIPTION_FIELDS} } }`;
export const UPDATE_LAB_GROUP_MUTATION = `mutation UpdateLabGroup($labGroup: String!) { updateLabGroup(labGroup: $labGroup) { id email firstName lastName preferLanguage accessMode avatar hasPassword cohort } }`;
export const POOL_QUOTAS_QUERY = `query PortalPoolQuotas($projectID: Int!) { poolQuotas(projectID: $projectID) { ${POOL_QUOTA_FIELDS} } }`;
export const PERSONAL_MODEL_QUOTAS_QUERY = `query PortalPersonalModelQuotas($projectID: Int!) { personalModelQuotas(projectID: $projectID) { ${PERSONAL_MODEL_QUOTA_FIELDS} } }`;
export const SKILLS_QUERY = `query PortalSkills { skills { ${SKILL_FIELDS} } }`;
export const DASHBOARD_QUERY = `query PortalDashboard($projectID: Int, $period: String!, $keyID: Int) { dashboard(projectID: $projectID, period: $period, keyID: $keyID) { requests successfulRequests usageCount inputTokens outputTokens cachedTokens totalTokens pricedCount cost models { modelID usageCount inputTokens outputTokens cachedTokens totalTokens pricedCount cost } days { day totalTokens } recentRequests { id createdAt status modelID usageReported totalTokens cost } } }`;
