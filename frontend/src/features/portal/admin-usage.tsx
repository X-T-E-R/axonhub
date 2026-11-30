import { Fragment, useMemo, useState } from 'react';
import { Navigate } from '@tanstack/react-router';
import { format } from 'date-fns';
import { useQuery } from '@tanstack/react-query';
import {
  ArrowDown,
  ArrowUp,
  ChevronDown,
  ChevronRight,
  Eye,
  EyeOff,
  Filter,
  KeyRound,
  RefreshCw,
  RotateCcw,
  Search,
  SlidersHorizontal,
  User as UserIcon,
} from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { useAuthStore } from '@/stores/authStore';
import { useMe } from '@/features/auth/data/auth';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Skeleton } from '@/components/ui/skeleton';
import { cn } from '@/lib/utils';
import {
  computeEffectiveDailySeries,
  computeModelLeaderboard,
  computeUsageSummary,
  fetchAdminPortalFeedback,
  fetchAdminPortalUsageStats,
  formatCacheRate,
  formatCompactCount,
  formatCompactTokens,
  formatRelativeActive,
  loadExcludeSelfPref,
  loadSelfKeyOverrides,
  resolveEffectiveBucket,
  saveExcludeSelfPref,
  saveSelfKeyOverrides,
  toggleRawKeySelfOverride,
  type AdminUsageGroupFilter,
  type AdminUsageItem,
  type AdminUsagePeriod,
  type AdminUsageSortKey,
  type SelfKeyOverrides,
} from './admin-usage-api';
import { AdminFeedbackPanel } from './admin-feedback-panel';
import { DailyTrendChart, MigrationCompareBar, ModelConsumptionList } from './admin-usage-charts';
import { canAccessPortalAdminFeedback, canAccessPortalAdminUsage } from './entry';
import { PortalError } from './layout';
import { cohortLabelKey } from './portal-helpers';

const PERIODS: { id: AdminUsagePeriod; labelKey: string }[] = [
  { id: 'today', labelKey: 'portal.adminUsage.period.today' },
  { id: 'yesterday', labelKey: 'portal.adminUsage.period.yesterday' },
  { id: '2d', labelKey: 'portal.adminUsage.period.2d' },
  { id: '7d', labelKey: 'portal.adminUsage.period.7d' },
  { id: '30d', labelKey: 'portal.adminUsage.period.30d' },
  { id: 'all', labelKey: 'portal.adminUsage.period.all' },
];

const GROUP_FILTERS: { id: AdminUsageGroupFilter; labelKey: string }[] = [
  { id: 'all', labelKey: 'portal.adminUsage.filter.all' },
  { id: 'portal', labelKey: 'portal.adminUsage.filter.portal' },
  { id: 'ren-group', labelKey: 'portal.adminUsage.filter.renGroup' },
  { id: 'cao-group', labelKey: 'portal.adminUsage.filter.caoGroup' },
  { id: 'external_raw', labelKey: 'portal.adminUsage.filter.externalRaw' },
  { id: 'inactive_portal', labelKey: 'portal.adminUsage.filter.inactivePortal' },
];

function formatWindowRange(
  startAt: string | undefined,
  endAt: string,
  timezone: string,
  allLabel: string
): string {
  try {
    const fmt = new Intl.DateTimeFormat('en-GB', {
      timeZone: timezone || 'UTC',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
    });
    const toStamp = (iso: string) => {
      const parts = fmt.formatToParts(new Date(iso));
      const get = (type: string) => parts.find((p) => p.type === type)?.value ?? '00';
      return `${get('month')}-${get('day')} ${get('hour')}:${get('minute')}`;
    };
    const endFmt = toStamp(endAt);
    if (!startAt) return `${allLabel} — ${endFmt}`;
    return `${toStamp(startAt)} — ${endFmt}`;
  } catch {
    try {
      const endFmt = format(new Date(endAt), 'MM-dd HH:mm');
      if (!startAt) return `${allLabel} — ${endFmt}`;
      return `${format(new Date(startAt), 'MM-dd HH:mm')} — ${endFmt}`;
    } catch {
      return endAt;
    }
  }
}

export default function PortalAdminUsage() {
  const { t, i18n } = useTranslation();
  const authUser = useAuthStore((s) => s.auth.user);
  const { data: meData } = useMe();
  const user = meData || authUser;

  const allowedUsage = canAccessPortalAdminUsage(user);
  const allowedFeedback = canAccessPortalAdminFeedback(user);

  const [mode, setMode] = useState<'usage' | 'feedback'>('usage');
  const [period, setPeriod] = useState<AdminUsagePeriod>('2d');
  const [excludeSelfKeys, setExcludeSelfKeys] = useState<boolean>(() => loadExcludeSelfPref());
  const [overrides, setOverrides] = useState<SelfKeyOverrides>(() => loadSelfKeyOverrides());
  const [groupFilter, setGroupFilter] = useState<AdminUsageGroupFilter>('all');
  const [search, setSearch] = useState('');
  const [sortKey, setSortKey] = useState<AdminUsageSortKey>('totalTokens');
  const [sortDir, setSortDir] = useState<'desc' | 'asc'>('desc');
  const [expandedId, setExpandedId] = useState<string | null>(null);

  const usageQuery = useQuery({
    queryKey: ['portal-admin-usage', period],
    queryFn: () => fetchAdminPortalUsageStats(period),
    enabled: allowedUsage,
    staleTime: 30_000,
  });

  const feedbackQuery = useQuery({
    queryKey: ['portal-admin-feedback'],
    queryFn: () => fetchAdminPortalFeedback(''),
    enabled: allowedUsage && allowedFeedback,
    staleTime: 30_000,
  });

  const allItems = usageQuery.data?.membersAndKeys ?? [];
  const rawKeyItems = useMemo(() => allItems.filter((it) => it.kind === 'raw_key'), [allItems]);

  const summary = useMemo(
    () => computeUsageSummary(allItems, overrides, excludeSelfKeys),
    [allItems, overrides, excludeSelfKeys]
  );

  const effectiveDailySeries = useMemo(
    () =>
      computeEffectiveDailySeries(
        usageQuery.data?.dailySeries ?? [],
        usageQuery.data?.rawKeyDaily ?? [],
        allItems,
        overrides
      ),
    [usageQuery.data?.dailySeries, usageQuery.data?.rawKeyDaily, allItems, overrides]
  );

  const baseIncludedItems = useMemo(() => {
    if (!excludeSelfKeys) return allItems;
    return allItems.filter((it) => resolveEffectiveBucket(it, overrides) !== 'self_raw');
  }, [allItems, overrides, excludeSelfKeys]);

  const filteredItems = useMemo(() => {
    const q = search.trim().toLowerCase();
    const list = baseIncludedItems.filter((item) => {
      const bucket = resolveEffectiveBucket(item, overrides);
      switch (groupFilter) {
        case 'portal':
          if (item.kind !== 'portal_user') return false;
          break;
        case 'ren-group':
          if (item.kind !== 'portal_user' || (item.cohort || '').toLowerCase() !== 'ren-group') return false;
          break;
        case 'cao-group':
          if (item.kind !== 'portal_user' || (item.cohort || '').toLowerCase() !== 'cao-group') return false;
          break;
        case 'external_raw':
          if (item.kind !== 'raw_key' || bucket !== 'external_raw') return false;
          break;
        case 'inactive_portal':
          if (item.kind !== 'portal_user' || item.status !== 'activated' || item.requests > 0) return false;
          break;
        default:
          break;
      }
      if (!q) return true;
      const cKey = item.kind === 'portal_user' ? cohortLabelKey(item.cohort) : null;
      const renderedBadge =
        item.kind === 'portal_user'
          ? cKey
            ? t(cKey)
            : item.groupLabel
          : bucket === 'self_raw'
            ? t('portal.adminUsage.badgeSelfRaw')
            : t('portal.adminUsage.badgeExternalRaw');
      const haystack = [
        item.displayName,
        item.subtitle,
        item.groupLabel,
        renderedBadge,
        item.cohort || '',
        item.keyId ? `#${item.keyId}` : '',
        ...item.models.map((m) => m.modelId),
      ]
        .join(' ')
        .toLowerCase();
      return haystack.includes(q);
    });

    const sorted = [...list].sort((a, b) => {
      let cmp = 0;
      if (sortKey === 'totalTokens') {
        cmp = a.totalTokens - b.totalTokens;
      } else if (sortKey === 'outputTokens') {
        cmp = a.outputTokens - b.outputTokens;
      } else if (sortKey === 'requests') {
        cmp = a.requests - b.requests;
      } else {
        const ta = a.lastActiveAt ? Date.parse(a.lastActiveAt) : 0;
        const tb = b.lastActiveAt ? Date.parse(b.lastActiveAt) : 0;
        cmp = ta - tb;
      }
      if (cmp === 0) cmp = a.totalTokens - b.totalTokens;
      if (cmp === 0) cmp = a.displayName.localeCompare(b.displayName);
      return sortDir === 'desc' ? -cmp : cmp;
    });
    return sorted;
  }, [baseIncludedItems, overrides, groupFilter, search, sortKey, sortDir]);

  const activeModelLeaderboard = useMemo(() => computeModelLeaderboard(filteredItems), [filteredItems]);
  const maxRowTokens = useMemo(() => Math.max(1, ...filteredItems.map((it) => it.totalTokens)), [filteredItems]);
  const openFeedbackCount = useMemo(
    () => (feedbackQuery.data ?? []).filter((it) => it.status === 'open').length,
    [feedbackQuery.data]
  );

  const hasCustomOverrides = overrides.addedSelfKeyIds.length > 0 || overrides.removedSelfKeyIds.length > 0;
  const hasFilters = groupFilter !== 'all' || search.trim() !== '';

  if (!allowedUsage) {
    return <Navigate to='/portal' replace />;
  }

  function handleToggleExcludeSelf() {
    const next = !excludeSelfKeys;
    setExcludeSelfKeys(next);
    saveExcludeSelfPref(next);
  }

  function handleToggleKeySelfBucket(item: AdminUsageItem) {
    const next = toggleRawKeySelfOverride(item, overrides);
    setOverrides(next);
    saveSelfKeyOverrides(next);
  }

  function handleResetSelfOverrides() {
    const empty: SelfKeyOverrides = { addedSelfKeyIds: [], removedSelfKeyIds: [] };
    setOverrides(empty);
    saveSelfKeyOverrides(empty);
  }

  function handleSort(nextKey: AdminUsageSortKey) {
    if (sortKey === nextKey) {
      setSortDir((prev) => (prev === 'desc' ? 'asc' : 'desc'));
    } else {
      setSortKey(nextKey);
      setSortDir('desc');
    }
  }

  function renderBucketBadge(item: AdminUsageItem) {
    const bucket = resolveEffectiveBucket(item, overrides);
    if (item.kind === 'portal_user') {
      const cKey = cohortLabelKey(item.cohort);
      const label = cKey ? t(cKey) : item.groupLabel;
      const isCao = (item.cohort || '').toLowerCase() === 'cao-group';
      return (
        <span
          className={cn(
            'inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[11px] font-medium',
            isCao
              ? 'border-emerald-700/25 bg-emerald-500/10 text-emerald-900 dark:border-emerald-400/30 dark:text-emerald-300'
              : 'border-primary/25 bg-primary/10 text-foreground'
          )}
        >
          {label}
        </span>
      );
    }
    if (bucket === 'self_raw') {
      return (
        <span className='border-border/80 bg-secondary text-muted-foreground inline-flex shrink-0 items-center rounded-full border px-2 py-0.5 text-[11px] font-medium'>
          {t('portal.adminUsage.badgeSelfRaw')}
        </span>
      );
    }
    return (
      <span className='inline-flex shrink-0 items-center rounded-full border border-amber-700/25 bg-amber-500/10 px-2 py-0.5 text-[11px] font-medium text-amber-900 dark:border-amber-400/30 dark:text-amber-300'>
        {t('portal.adminUsage.badgeExternalRaw')}
      </span>
    );
  }

  function renderSortHeader(key: AdminUsageSortKey, label: string, alignRight = true) {
    const active = sortKey === key;
    return (
      <button
        type='button'
        data-testid={`sort-col-${key}`}
        onClick={() => handleSort(key)}
        className={cn(
          'inline-flex items-center gap-1 text-xs font-medium transition-colors',
          alignRight && 'ml-auto justify-end',
          active ? 'text-foreground font-semibold' : 'text-muted-foreground hover:text-foreground'
        )}
      >
        <span>{label}</span>
        {active &&
          (sortDir === 'desc' ? (
            <ArrowDown className='text-primary size-3.5 shrink-0' aria-hidden='true' />
          ) : (
            <ArrowUp className='text-primary size-3.5 shrink-0' aria-hidden='true' />
          ))}
      </button>
    );
  }

  function renderExpandedDetail(item: AdminUsageItem) {
    const bucket = resolveEffectiveBucket(item, overrides);
    const isSelf = bucket === 'self_raw';
    const itemTotal = Math.max(1, item.totalTokens);

    return (
      <div
        data-testid={`member-detail-${item.id}`}
        className='border-border/60 bg-secondary/35 space-y-3 border-t px-4 py-4 sm:px-6'
      >
        <div className='flex flex-wrap items-center justify-between gap-2'>
          <div className='flex flex-wrap items-center gap-3 text-xs tabular-nums'>
            <span className='text-foreground font-semibold'>{t('portal.adminUsage.modelBreakdownTitle')}</span>
            <span className='text-muted-foreground font-mono'>
              {t('portal.adminUsage.uncachedShort')} {formatCompactTokens(item.uncachedInputTokens)} ·{' '}
              {t('portal.adminUsage.cachedShort')} {formatCompactTokens(item.cachedInputTokens)} (
              {formatCacheRate(item.cacheHitRate)}) · {t('portal.adminUsage.outputShort')}{' '}
              {formatCompactTokens(item.outputTokens)}
            </span>
          </div>

          {item.kind === 'raw_key' && item.keyId && (
            <Button
              type='button'
              variant='outline'
              size='sm'
              data-testid={`toggle-self-key-${item.keyId}`}
              onClick={(e) => {
                e.stopPropagation();
                handleToggleKeySelfBucket(item);
              }}
              className='h-7 text-xs'
            >
              {isSelf ? (
                <>
                  <Eye className='mr-1.5 size-3.5' aria-hidden='true' />
                  <span>{t('portal.adminUsage.moveToExternalCompare')}</span>
                </>
              ) : (
                <>
                  <EyeOff className='mr-1.5 size-3.5' aria-hidden='true' />
                  <span>{t('portal.adminUsage.moveToSelfExclude')}</span>
                </>
              )}
            </Button>
          )}
        </div>

        {item.models.length === 0 ? (
          <p className='text-muted-foreground py-2 text-xs'>{t('portal.adminUsage.memberNoUsageInWindow')}</p>
        ) : (
          <>
            {/* Desktop / Tablet 6-column model breakdown table */}
            <div className='border-border/70 bg-background/85 hidden overflow-x-auto rounded-lg border sm:block'>
              <table className='w-full border-collapse text-left text-xs tabular-nums'>
                <thead>
                  <tr className='border-border/70 text-muted-foreground border-b'>
                    <th className='px-3 py-2 font-medium'>{t('portal.model')}</th>
                    <th className='px-3 py-2 text-right font-medium'>{t('portal.requests')}</th>
                    <th className='px-3 py-2 text-right font-medium'>{t('portal.adminUsage.uncachedInputCol')}</th>
                    <th className='px-3 py-2 text-right font-medium'>{t('portal.adminUsage.cachedInputCol')}</th>
                    <th className='px-3 py-2 text-right font-medium'>{t('portal.adminUsage.outputCol')}</th>
                    <th className='px-3 py-2 text-right font-medium'>{t('portal.adminUsage.totalCol')}</th>
                  </tr>
                </thead>
                <tbody className='divide-border/50 divide-y'>
                  {item.models.map((m) => {
                    const share = (m.totalTokens / itemTotal) * 100;
                    return (
                      <tr key={m.modelId} className='hover:bg-secondary/40 transition-colors'>
                        <td className='px-3 py-2'>
                          <div className='flex items-center gap-2'>
                            <span className='text-foreground font-mono font-medium'>{m.modelId}</span>
                            <span className='text-muted-foreground font-mono text-[11px]'>{share.toFixed(1)}%</span>
                          </div>
                        </td>
                        <td className='px-3 py-2 text-right font-mono'>{formatCompactCount(m.requests)}</td>
                        <td className='text-muted-foreground px-3 py-2 text-right font-mono'>
                          {formatCompactTokens(m.uncachedInputTokens)}
                        </td>
                        <td className='text-muted-foreground px-3 py-2 text-right font-mono'>
                          {formatCompactTokens(m.cachedInputTokens)}{' '}
                          <span className='text-[10px]'>({formatCacheRate(m.cacheHitRate)})</span>
                        </td>
                        <td className='text-foreground px-3 py-2 text-right font-mono font-semibold'>
                          {formatCompactTokens(m.outputTokens)}
                        </td>
                        <td className='text-foreground px-3 py-2 text-right font-mono'>
                          {formatCompactTokens(m.totalTokens)}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>

            {/* Mobile stacked model breakdown list (zero wrapping/clipping at 390px) */}
            <div className='border-border/70 bg-background/85 divide-border/50 divide-y rounded-lg border sm:hidden'>
              {item.models.map((m) => {
                const share = (m.totalTokens / itemTotal) * 100;
                return (
                  <div key={m.modelId} className='space-y-1.5 px-3 py-2.5 text-xs tabular-nums'>
                    <div className='flex items-baseline justify-between gap-2'>
                      <span className='text-foreground truncate font-mono font-semibold'>{m.modelId}</span>
                      <span className='text-foreground shrink-0 font-mono font-medium'>
                        {formatCompactTokens(m.totalTokens)}{' '}
                        <span className='text-muted-foreground text-[10px]'>({share.toFixed(1)}%)</span>
                      </span>
                    </div>
                    <div className='text-muted-foreground flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5 font-mono text-[11px]'>
                      <span>
                        {t('portal.adminUsage.outputShort')}{' '}
                        <strong className='text-primary font-semibold'>{formatCompactTokens(m.outputTokens)}</strong>
                        {' · '}
                        {formatCompactCount(m.requests)} {t('portal.adminUsage.reqUnit')}
                      </span>
                      <span>
                        {t('portal.adminUsage.cacheShort')} {formatCacheRate(m.cacheHitRate)}
                      </span>
                    </div>
                  </div>
                );
              })}
            </div>
          </>
        )}
      </div>
    );
  }

  return (
    <div data-testid='portal-admin-usage-page' className='space-y-7 pb-10'>
      {/* Header + Top Mode Switcher */}
      <header className='flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between'>
        <div className='min-w-0 space-y-1'>
          <h1 className='text-foreground text-2xl leading-[1.26] font-semibold tracking-normal sm:text-[28px]'>
            {t('portal.adminUsage.title')}
          </h1>
          <p className='text-muted-foreground font-mono text-xs tabular-nums'>
            {usageQuery.data?.window
              ? `${formatWindowRange(
                  usageQuery.data.window.startAt,
                  usageQuery.data.window.endAt,
                  usageQuery.data.window.timezone,
                  t('portal.adminUsage.allTimeStart')
                )} · ${usageQuery.data.window.timezone}`
              : t('portal.adminUsage.subtitle')}
          </p>
        </div>

        <div className='flex flex-wrap items-center gap-2'>
          <div
            role='tablist'
            aria-label={t('portal.adminUsage.modeSwitchLabel')}
            className='bg-secondary/85 inline-flex items-center gap-1 rounded-lg p-1'
          >
            <button
              type='button'
              role='tab'
              aria-selected={mode === 'usage'}
              data-testid='admin-mode-usage'
              onClick={() => setMode('usage')}
              className={cn(
                'min-h-8 rounded-md px-3 text-xs font-medium transition-colors',
                mode === 'usage' ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
              )}
            >
              {t('portal.adminUsage.tabUsage')}
            </button>
            {allowedFeedback && (
              <button
                type='button'
                role='tab'
                aria-selected={mode === 'feedback'}
                data-testid='admin-mode-feedback'
                onClick={() => setMode('feedback')}
                className={cn(
                  'inline-flex min-h-8 items-center gap-1.5 rounded-md px-3 text-xs font-medium transition-colors',
                  mode === 'feedback'
                    ? 'bg-background text-foreground shadow-2xs'
                    : 'text-muted-foreground hover:text-foreground'
                )}
              >
                <span>{t('portal.adminUsage.tabFeedback')}</span>
                {openFeedbackCount > 0 && (
                  <span
                    data-testid='admin-feedback-open-badge'
                    className='bg-primary text-primary-foreground rounded-full px-1.5 py-0.2 font-mono text-[10px] leading-4 font-semibold tabular-nums'
                  >
                    {openFeedbackCount}
                  </span>
                )}
              </button>
            )}
          </div>

          <Button
            type='button'
            variant='outline'
            size='icon'
            aria-label={t('portal.adminUsage.refresh')}
            onClick={() => {
              void usageQuery.refetch();
              if (allowedFeedback) void feedbackQuery.refetch();
            }}
            className='size-9 shrink-0'
          >
            <RefreshCw className={cn('size-4', (usageQuery.isFetching || feedbackQuery.isFetching) && 'animate-spin')} />
          </Button>
        </div>
      </header>

      {mode === 'feedback' && allowedFeedback ? (
        <AdminFeedbackPanel
          items={feedbackQuery.data ?? []}
          isLoading={feedbackQuery.isLoading}
          error={feedbackQuery.error}
          onRetry={() => void feedbackQuery.refetch()}
        />
      ) : usageQuery.error ? (
        <PortalError error={usageQuery.error} retry={() => void usageQuery.refetch()} />
      ) : (
        <div className='space-y-6'>
          {/* Controls Toolbar */}
          <div className='space-y-3'>
            {/* Row 1: Period tabs + Exclude self raw keys toggle */}
            <div className='flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between'>
              <div
                role='tablist'
                aria-label={t('portal.adminUsage.periodLabel')}
                data-testid='admin-usage-period-tabs'
                className='bg-secondary/80 inline-flex flex-wrap items-center gap-1 rounded-lg p-1'
              >
                {PERIODS.map((p) => {
                  const active = period === p.id;
                  return (
                    <button
                      key={p.id}
                      type='button'
                      role='tab'
                      aria-selected={active}
                      data-testid={`period-tab-${p.id}`}
                      onClick={() => setPeriod(p.id)}
                      className={cn(
                        'min-h-8 rounded-md px-2.5 text-xs font-medium transition-colors',
                        active ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
                      )}
                    >
                      {t(p.labelKey)}
                    </button>
                  );
                })}
              </div>

              {/* Self-Key Exclusion Switch + Customizer Popover */}
              <div className='flex flex-wrap items-center gap-2'>
                <button
                  type='button'
                  role='switch'
                  aria-checked={excludeSelfKeys}
                  data-testid='exclude-self-keys-toggle'
                  onClick={handleToggleExcludeSelf}
                  className={cn(
                    'inline-flex min-h-9 items-center gap-2 rounded-full border px-3.5 text-xs font-medium tabular-nums transition-colors',
                    excludeSelfKeys
                      ? 'border-primary/40 bg-primary/10 text-foreground'
                      : 'border-border bg-background text-muted-foreground hover:text-foreground'
                  )}
                >
                  {excludeSelfKeys ? (
                    <EyeOff className='text-primary size-3.5 shrink-0' aria-hidden='true' />
                  ) : (
                    <Eye className='size-3.5 shrink-0' aria-hidden='true' />
                  )}
                  <span>
                    {excludeSelfKeys
                      ? t('portal.adminUsage.excludeSelfActive', {
                          count: summary.excludedSelfKeyCount,
                          tokens: formatCompactTokens(summary.excludedSelfTokens),
                        })
                      : t('portal.adminUsage.excludeSelfInactive', {
                          count: summary.excludedSelfKeyCount,
                        })}
                  </span>
                </button>

                {rawKeyItems.length > 0 && (
                  <Popover>
                    <PopoverTrigger asChild>
                      <Button
                        type='button'
                        variant='outline'
                        size='sm'
                        data-testid='manage-self-keys-btn'
                        className='h-9 gap-1.5 rounded-full px-3 text-xs'
                      >
                        <SlidersHorizontal className='size-3.5' aria-hidden='true' />
                        <span>{t('portal.adminUsage.manageSelfList')}</span>
                      </Button>
                    </PopoverTrigger>
                    <PopoverContent align='end' className='w-80 space-y-3 p-3.5'>
                      <div className='flex items-center justify-between gap-2'>
                        <p className='text-foreground text-xs font-semibold'>{t('portal.adminUsage.manageSelfListTitle')}</p>
                        {hasCustomOverrides && (
                          <button
                            type='button'
                            onClick={handleResetSelfOverrides}
                            className='text-primary inline-flex items-center gap-1 text-[11px] font-medium hover:underline'
                          >
                            <RotateCcw className='size-3' aria-hidden='true' />
                            <span>{t('portal.adminUsage.resetSelfDefaults')}</span>
                          </button>
                        )}
                      </div>
                      <p className='text-muted-foreground text-[11px] leading-relaxed'>
                        {t('portal.adminUsage.manageSelfListHint')}
                      </p>
                      <div className='max-h-56 space-y-1 overflow-y-auto'>
                        {rawKeyItems.map((rk) => {
                          const isSelf = resolveEffectiveBucket(rk, overrides) === 'self_raw';
                          return (
                            <label
                              key={rk.id}
                              className='hover:bg-secondary/60 flex cursor-pointer items-center justify-between gap-2 rounded-md px-2 py-1.5 text-xs'
                            >
                              <span className='flex min-w-0 items-center gap-2'>
                                <input
                                  type='checkbox'
                                  checked={isSelf}
                                  onChange={() => handleToggleKeySelfBucket(rk)}
                                  className='accent-primary size-3.5 shrink-0 rounded'
                                />
                                <span className='truncate font-medium'>{rk.displayName}</span>
                              </span>
                              <span className='text-muted-foreground shrink-0 font-mono text-[11px] tabular-nums'>
                                {formatCompactTokens(rk.totalTokens)}
                              </span>
                            </label>
                          );
                        })}
                      </div>
                    </PopoverContent>
                  </Popover>
                )}
              </div>
            </div>

            {/* Row 2: Group filter capsules + Search */}
            <div className='flex flex-col gap-2.5 lg:flex-row lg:items-center lg:justify-between'>
              <div
                role='tablist'
                aria-label={t('portal.adminUsage.groupFilterLabel')}
                data-testid='admin-usage-group-filters'
                className='flex flex-wrap items-center gap-1.5'
              >
                {GROUP_FILTERS.map((flt) => {
                  const active = groupFilter === flt.id;
                  return (
                    <button
                      key={flt.id}
                      type='button'
                      role='tab'
                      aria-selected={active}
                      data-testid={`group-filter-${flt.id}`}
                      onClick={() => setGroupFilter(flt.id)}
                      className={cn(
                        'min-h-8 rounded-full border px-3 text-xs font-medium transition-colors',
                        active
                          ? 'border-foreground bg-foreground text-background'
                          : 'border-border/80 bg-background text-muted-foreground hover:text-foreground'
                      )}
                    >
                      {t(flt.labelKey)}
                      {flt.id === 'inactive_portal' && summary.inactivePortalMembers > 0 && (
                        <span className='ml-1 font-mono opacity-80'>({summary.inactivePortalMembers})</span>
                      )}
                    </button>
                  );
                })}
              </div>

              <div className='relative w-full lg:w-64'>
                <Search
                  className='text-muted-foreground pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2'
                  aria-hidden='true'
                />
                <Input
                  aria-label={t('portal.adminUsage.searchPlaceholder')}
                  placeholder={t('portal.adminUsage.searchPlaceholder')}
                  data-testid='admin-usage-search'
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  className='bg-background h-9 pl-9 text-sm'
                />
              </div>
            </div>
          </div>

          {usageQuery.isLoading ? (
            <div className='space-y-5'>
              <Skeleton className='h-24 w-full rounded-xl' />
              <Skeleton className='h-24 w-full rounded-xl' />
              <div className='grid gap-5 lg:grid-cols-2'>
                <Skeleton className='h-64 w-full rounded-xl' />
                <Skeleton className='h-64 w-full rounded-xl' />
              </div>
              <Skeleton className='h-72 w-full rounded-xl' />
            </div>
          ) : (
            <>
              {/* Top 4-Column Hairline KPI Strip (No nested heavy cards) */}
              <section
                data-testid='admin-usage-kpi-strip'
                aria-label={t('portal.adminUsage.kpiRegionLabel')}
                className='border-border/75 grid grid-cols-2 gap-x-6 gap-y-5 border-y py-4 sm:grid-cols-4 sm:gap-y-0 sm:divide-x sm:divide-border/60'
              >
                <div className='space-y-1'>
                  <p className='text-muted-foreground text-xs font-medium'>{t('portal.adminUsage.kpiRequests')}</p>
                  <p className='text-foreground font-mono text-2xl font-semibold tracking-tight tabular-nums'>
                    {formatCompactCount(summary.total.requests)}
                  </p>
                  <p className='text-muted-foreground font-mono text-[11px] tabular-nums'>
                    {t('portal.adminUsage.portalShort')} {formatCompactCount(summary.portal.requests)} ·{' '}
                    {t('portal.adminUsage.externalShort')} {formatCompactCount(summary.externalRaw.requests)}
                    {!excludeSelfKeys &&
                      ` · ${t('portal.adminUsage.selfShort')} ${formatCompactCount(summary.selfRaw.requests)}`}
                  </p>
                </div>

                <div className='space-y-1 sm:pl-6'>
                  <p className='text-muted-foreground text-xs font-medium'>{t('portal.adminUsage.kpiOutputTokens')}</p>
                  <p className='text-primary font-mono text-2xl font-semibold tracking-tight tabular-nums'>
                    {formatCompactTokens(summary.total.outputTokens)}
                  </p>
                  <p className='text-muted-foreground font-mono text-[11px] tabular-nums'>
                    {t('portal.adminUsage.portalShort')} {formatCompactTokens(summary.portal.outputTokens)} ·{' '}
                    {t('portal.adminUsage.externalShort')} {formatCompactTokens(summary.externalRaw.outputTokens)}
                    {!excludeSelfKeys &&
                      ` · ${t('portal.adminUsage.selfShort')} ${formatCompactTokens(summary.selfRaw.outputTokens)}`}
                  </p>
                </div>

                <div className='space-y-1 sm:pl-6'>
                  <p className='text-muted-foreground text-xs font-medium'>{t('portal.adminUsage.kpiTotalTokens')}</p>
                  <p className='text-foreground font-mono text-2xl font-semibold tracking-tight tabular-nums'>
                    {formatCompactTokens(summary.total.totalTokens)}
                  </p>
                  <p className='text-muted-foreground font-mono text-[11px] tabular-nums'>
                    {t('portal.adminUsage.cacheHitRateLabel')} {formatCacheRate(summary.total.cacheHitRate)}
                  </p>
                </div>

                <div className='space-y-1 sm:pl-6'>
                  <p className='text-muted-foreground text-xs font-medium'>{t('portal.adminUsage.kpiActiveMembers')}</p>
                  <p className='text-foreground font-mono text-2xl font-semibold tracking-tight tabular-nums'>
                    {summary.activePortalMembers}
                    <span className='text-muted-foreground text-base font-normal'>
                      {' '}
                      / {summary.registeredPortalMembers}
                    </span>
                  </p>
                  <p className='text-muted-foreground text-[11px] tabular-nums'>
                    {t('portal.adminUsage.inactiveMembersHint', { count: summary.inactivePortalMembers })}
                  </p>
                </div>
              </section>

              {/* Portal New Key vs External Raw Old Key Comparison Bar */}
              <MigrationCompareBar summary={summary} excludeSelfKeys={excludeSelfKeys} />

              {/* Mid Dual-Column Analytics: Daily Stacked Trend + Model Leaderboard */}
              <div className='grid gap-5 lg:grid-cols-[minmax(0,1.25fr)_minmax(0,1fr)]'>
                <DailyTrendChart
                  series={effectiveDailySeries}
                  excludeSelfKeys={excludeSelfKeys}
                  dailyRangeDays={usageQuery.data?.window.dailyRangeDays ?? 7}
                />
                <ModelConsumptionList
                  models={activeModelLeaderboard}
                  onSelectModel={(modelId) => setSearch(modelId)}
                />
              </div>

              {/* Primary Protagonist: Per-Member & Per-Key Usage Leaderboard */}
              <section data-testid='admin-usage-leaderboard' className='space-y-3'>
                <div className='flex flex-wrap items-center justify-between gap-2'>
                  <div className='flex items-center gap-2'>
                    <h2 className='text-foreground text-base font-semibold'>
                      {t('portal.adminUsage.leaderboardTitle')}
                    </h2>
                    <span className='bg-secondary text-muted-foreground rounded-full px-2 py-0.5 font-mono text-xs tabular-nums'>
                      {filteredItems.length}
                    </span>
                  </div>

                  <div className='flex items-center gap-3 text-xs'>
                    <span className='text-muted-foreground hidden sm:inline'>
                      {t('portal.adminUsage.clickRowHint')}
                    </span>
                    {hasFilters && (
                      <button
                        type='button'
                        onClick={() => {
                          setGroupFilter('all');
                          setSearch('');
                        }}
                        className='text-primary inline-flex items-center gap-1 font-medium underline-offset-4 hover:underline'
                      >
                        <Filter className='size-3' aria-hidden='true' />
                        <span>{t('portal.resetFilters')}</span>
                      </button>
                    )}
                  </div>
                </div>

                {filteredItems.length === 0 ? (
                  <div className='border-border/70 border-y py-12 text-center'>
                    <p className='text-muted-foreground text-sm'>{t('portal.adminUsage.noMatchingRows')}</p>
                  </div>
                ) : (
                  <>
                    {/* Desktop Editorial Table (md+) */}
                    <div className='border-border/75 hidden overflow-hidden border-y md:block'>
                      <table className='w-full border-collapse text-left text-sm'>
                        <thead>
                          <tr className='border-border/70 bg-secondary/45 border-b text-xs'>
                            <th className='text-muted-foreground w-11 py-2.5 pl-3 font-medium'>#</th>
                            <th className='text-muted-foreground py-2.5 pr-3 font-medium'>
                              {t('portal.adminUsage.colIdentity')}
                            </th>
                            <th className='w-24 py-2.5 pr-3 text-right'>
                              {renderSortHeader('requests', t('portal.requests'))}
                            </th>
                            <th className='w-28 py-2.5 pr-3 text-right'>
                              {renderSortHeader('outputTokens', t('portal.adminUsage.outputCol'))}
                            </th>
                            <th className='w-36 py-2.5 pr-3 text-right'>
                              {renderSortHeader('totalTokens', t('portal.adminUsage.totalCol'))}
                            </th>
                            <th className='text-muted-foreground py-2.5 pr-3 font-medium'>
                              {t('portal.adminUsage.colTopModels')}
                            </th>
                            <th className='w-28 py-2.5 pr-3 text-right'>
                              {renderSortHeader('lastActiveAt', t('portal.adminUsage.colLastActive'))}
                            </th>
                          </tr>
                        </thead>
                        <tbody className='divide-border/60 divide-y'>
                          {filteredItems.map((item, idx) => {
                            const isExpanded = expandedId === item.id;
                            const barPct = item.totalTokens > 0 ? Math.max(2, (item.totalTokens / maxRowTokens) * 100) : 0;
                            const topModels = item.models.slice(0, 2);
                            const extraModels = Math.max(0, item.models.length - 2);
                            return (
                              <Fragment key={item.id}>
                                <tr
                                  data-testid={`leaderboard-row-${item.id}`}
                                  onClick={() => setExpandedId(isExpanded ? null : item.id)}
                                  className={cn(
                                    'cursor-pointer transition-colors',
                                    isExpanded ? 'bg-secondary/55' : 'hover:bg-secondary/35'
                                  )}
                                >
                                  <td className='text-muted-foreground py-3 pl-3 align-top font-mono text-xs tabular-nums'>
                                    <div className='flex items-center gap-1'>
                                      {isExpanded ? (
                                        <ChevronDown className='text-primary size-3.5 shrink-0' aria-hidden='true' />
                                      ) : (
                                        <ChevronRight className='size-3.5 shrink-0' aria-hidden='true' />
                                      )}
                                      <span>{item.totalTokens > 0 ? idx + 1 : '—'}</span>
                                    </div>
                                  </td>
                                  <td className='max-w-[260px] py-3 pr-3 align-top'>
                                    <div className='flex items-start gap-2'>
                                      {item.kind === 'portal_user' ? (
                                        <UserIcon
                                          className='text-primary/80 mt-0.5 size-3.5 shrink-0'
                                          aria-hidden='true'
                                        />
                                      ) : (
                                        <KeyRound
                                          className='mt-0.5 size-3.5 shrink-0 text-amber-700 dark:text-amber-400'
                                          aria-hidden='true'
                                        />
                                      )}
                                      <div className='min-w-0 space-y-1'>
                                        <div className='flex flex-wrap items-center gap-1.5'>
                                          <span className='text-foreground truncate font-medium'>
                                            {item.displayName}
                                          </span>
                                          {renderBucketBadge(item)}
                                        </div>
                                        <p className='text-muted-foreground truncate font-mono text-[11px]'>
                                          {item.subtitle}
                                        </p>
                                      </div>
                                    </div>
                                  </td>
                                  <td className='text-foreground py-3 pr-3 text-right align-top font-mono text-xs tabular-nums'>
                                    {formatCompactCount(item.requests)}
                                  </td>
                                  <td className='text-foreground py-3 pr-3 text-right align-top font-mono text-xs font-semibold tabular-nums'>
                                    {formatCompactTokens(item.outputTokens)}
                                  </td>
                                  <td className='py-3 pr-3 text-right align-top font-mono text-xs tabular-nums'>
                                    <div className='space-y-1'>
                                      <div className='text-foreground font-medium'>
                                        {formatCompactTokens(item.totalTokens)}
                                      </div>
                                      <div className='bg-secondary/80 ml-auto h-1 w-24 overflow-hidden rounded-full'>
                                        <div
                                          style={{ width: `${barPct}%` }}
                                          className={cn(
                                            'h-full rounded-full',
                                            item.kind === 'portal_user'
                                              ? 'bg-primary'
                                              : resolveEffectiveBucket(item, overrides) === 'self_raw'
                                                ? 'bg-stone-500/75'
                                                : 'bg-amber-600/85'
                                          )}
                                        />
                                      </div>
                                      {item.totalTokens > 0 && (
                                        <div className='text-muted-foreground text-[10px]'>
                                          {t('portal.adminUsage.cacheShort')} {formatCacheRate(item.cacheHitRate)}
                                        </div>
                                      )}
                                    </div>
                                  </td>
                                  <td className='py-3 pr-3 align-top'>
                                    {topModels.length === 0 ? (
                                      <span className='text-muted-foreground text-xs'>—</span>
                                    ) : (
                                      <div className='flex flex-wrap gap-1'>
                                        {topModels.map((m) => (
                                          <span
                                            key={m.modelId}
                                            className='bg-secondary/80 text-foreground max-w-36 truncate rounded px-1.5 py-0.5 font-mono text-[11px]'
                                          >
                                            {m.modelId}
                                          </span>
                                        ))}
                                        {extraModels > 0 && (
                                          <span className='text-muted-foreground px-1 py-0.5 font-mono text-[11px]'>
                                            +{extraModels}
                                          </span>
                                        )}
                                      </div>
                                    )}
                                  </td>
                                  <td className='text-muted-foreground py-3 pr-3 text-right align-top font-mono text-xs tabular-nums'>
                                    {formatRelativeActive(
                                      item.lastActiveAt,
                                      i18n.language,
                                      t('portal.adminUsage.neverActive')
                                    )}
                                  </td>
                                </tr>
                                {isExpanded && (
                                  <tr>
                                    <td colSpan={7} className='p-0'>
                                      {renderExpandedDetail(item)}
                                    </td>
                                  </tr>
                                )}
                              </Fragment>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>

                    {/* Mobile Stacked Ledger (< md, zero horizontal overflow) */}
                    <div className='border-border/75 divide-border/60 divide-y border-y md:hidden'>
                      {/* Mobile sort bar */}
                      <div className='bg-secondary/45 flex items-center justify-between gap-2 px-3 py-2 text-xs'>
                        <span className='text-muted-foreground'>{t('portal.adminUsage.sortByLabel')}</span>
                        <div className='flex items-center gap-2'>
                          {renderSortHeader('totalTokens', t('portal.adminUsage.totalShort'), false)}
                          {renderSortHeader('outputTokens', t('portal.adminUsage.outputShort'), false)}
                          {renderSortHeader('requests', t('portal.requests'), false)}
                        </div>
                      </div>

                      {filteredItems.map((item, idx) => {
                        const isExpanded = expandedId === item.id;
                        const barPct = item.totalTokens > 0 ? Math.max(2, (item.totalTokens / maxRowTokens) * 100) : 0;
                        return (
                          <div key={item.id} data-testid={`mobile-leaderboard-row-${item.id}`}>
                            <button
                              type='button'
                              onClick={() => setExpandedId(isExpanded ? null : item.id)}
                              className={cn(
                                'w-full space-y-2.5 px-3 py-3.5 text-left transition-colors',
                                isExpanded ? 'bg-secondary/50' : 'hover:bg-secondary/30'
                              )}
                            >
                              <div className='flex items-start justify-between gap-2'>
                                <div className='min-w-0 space-y-0.5'>
                                  <div className='flex flex-wrap items-center gap-1.5'>
                                    <span className='text-muted-foreground font-mono text-xs tabular-nums'>
                                      {item.totalTokens > 0 ? `#${idx + 1}` : '—'}
                                    </span>
                                    <span className='text-foreground truncate text-sm font-semibold'>
                                      {item.displayName}
                                    </span>
                                    {renderBucketBadge(item)}
                                  </div>
                                  <p className='text-muted-foreground truncate font-mono text-[11px]'>{item.subtitle}</p>
                                </div>
                                {isExpanded ? (
                                  <ChevronDown className='text-primary mt-0.5 size-4 shrink-0' aria-hidden='true' />
                                ) : (
                                  <ChevronRight className='text-muted-foreground mt-0.5 size-4 shrink-0' aria-hidden='true' />
                                )}
                              </div>

                              <div className='grid grid-cols-3 gap-2 font-mono text-xs tabular-nums'>
                                <div>
                                  <span className='text-muted-foreground block font-sans text-[10px]'>
                                    {t('portal.adminUsage.outputCol')}
                                  </span>
                                  <span className='text-primary font-semibold'>
                                    {formatCompactTokens(item.outputTokens)}
                                  </span>
                                </div>
                                <div>
                                  <span className='text-muted-foreground block font-sans text-[10px]'>
                                    {t('portal.adminUsage.totalCol')}
                                  </span>
                                  <span className='text-foreground font-medium'>
                                    {formatCompactTokens(item.totalTokens)}
                                  </span>
                                </div>
                                <div className='text-right'>
                                  <span className='text-muted-foreground block font-sans text-[10px]'>
                                    {t('portal.requests')}
                                  </span>
                                  <span className='text-foreground'>{formatCompactCount(item.requests)}</span>
                                </div>
                              </div>

                              <div className='bg-secondary/80 h-1 w-full overflow-hidden rounded-full'>
                                <div
                                  style={{ width: `${barPct}%` }}
                                  className={cn(
                                    'h-full rounded-full',
                                    item.kind === 'portal_user'
                                      ? 'bg-primary'
                                      : resolveEffectiveBucket(item, overrides) === 'self_raw'
                                        ? 'bg-stone-500/75'
                                        : 'bg-amber-600/85'
                                  )}
                                />
                              </div>

                              <div className='flex items-center justify-between gap-2 text-[11px]'>
                                <div className='flex min-w-0 flex-wrap gap-1'>
                                  {item.models.slice(0, 2).map((m) => (
                                    <span
                                      key={m.modelId}
                                      className='bg-secondary/80 text-foreground max-w-32 truncate rounded px-1.5 py-0.5 font-mono text-[10px]'
                                    >
                                      {m.modelId}
                                    </span>
                                  ))}
                                </div>
                                <span className='text-muted-foreground shrink-0 font-mono tabular-nums'>
                                  {formatRelativeActive(
                                    item.lastActiveAt,
                                    i18n.language,
                                    t('portal.adminUsage.neverActive')
                                  )}
                                </span>
                              </div>
                            </button>
                            {isExpanded && renderExpandedDetail(item)}
                          </div>
                        );
                      })}
                    </div>
                  </>
                )}
              </section>
            </>
          )}
        </div>
      )}
    </div>
  );
}
