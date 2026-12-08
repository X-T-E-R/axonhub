import { useMemo, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { QuotaWindowBars } from '@/components/quota-window-bars';
import { useSharedMinuteNow } from '@/lib/quota-clock';
import { formatQuotaAmount } from '@/lib/quota-format';
import { cn } from '@/lib/utils';
import type { PortalModel, PortalPersonalModelQuota, PortalSeriesQuota } from './data';
import {
  deriveModelAccessPolicy,
  extractSeriesContextBadge,
  formatPersonalQuotaBoostLabel,
  formatPersonalQuotaResetLabel,
  formatQuotaCompactNumber,
  getPersonalQuotaDimensions,
  groupModelSeries,
  matchPersonalQuotasForSeries,
  resolveSeriesRawApiFormats,
  resolveSeriesWireFormatLabels,
  toQuotaBarWindows,
  type ModelAccessPolicy,
  type ModelAccessTier,
  type ModelGroupMode,
  type PersonalQuotaDimension,
  type PortalHarnessSurface,
} from './portal-helpers';

interface PoolQuotaLedgerProps {
  series: PortalSeriesQuota[];
  modelMap?: Map<string, PortalModel>;
  personalQuotas?: PortalPersonalModelQuota[];
  currencyCode?: string;
  groupMode?: ModelGroupMode;
  showSpecChips?: boolean;
  className?: string;
}

const AVAILABILITY_META: Record<string, { labelKey: string; dotClass: string; textClass: string }> = {
  abundant: {
    labelKey: 'portal.availability.abundant',
    dotClass: 'bg-emerald-600 dark:bg-emerald-400',
    textClass: 'text-emerald-800 dark:text-emerald-300',
  },
  healthy: {
    labelKey: 'portal.availability.healthy',
    dotClass: 'bg-primary',
    textClass: 'text-foreground',
  },
  limited: {
    labelKey: 'portal.availability.limited',
    dotClass: 'bg-amber-600 dark:bg-amber-400',
    textClass: 'text-amber-800 dark:text-amber-300',
  },
  maintenance: {
    labelKey: 'portal.availability.maintenance',
    dotClass: 'bg-stone-500',
    textClass: 'text-muted-foreground',
  },
  unavailable: {
    labelKey: 'portal.availability.unavailable',
    dotClass: 'bg-destructive',
    textClass: 'text-destructive',
  },
  unknown: {
    labelKey: 'portal.availability.unknown',
    dotClass: 'bg-muted-foreground/60',
    textClass: 'text-muted-foreground',
  },
};

const ACCESS_TIER_CHIP_CLASS: Record<ModelAccessTier, string> = {
  api_allowed:
    'border-emerald-700/25 bg-emerald-500/10 text-emerald-900 dark:border-emerald-400/30 dark:text-emerald-300',
  codex_harness: 'border-primary/30 bg-primary/10 text-foreground',
  other_harness: 'border-stone-500/35 bg-stone-500/10 text-foreground',
  kiki_only:
    'border-amber-700/25 bg-amber-500/10 text-amber-900 dark:border-amber-400/30 dark:text-amber-300',
  internal_auto: 'border-border/80 bg-secondary/75 text-muted-foreground',
  cloud_media: 'border-primary/30 bg-primary/10 text-foreground',
};

const SURFACE_BADGE_META: Record<PortalHarnessSurface, { labelKey: string; chipClass: string }> = {
  kiki: {
    labelKey: 'portal.surfaceBadge.kiki',
    chipClass: 'border-border/85 bg-secondary/75 text-foreground',
  },
  codex: {
    labelKey: 'portal.surfaceBadge.codex',
    chipClass: 'border-primary/35 bg-primary/10 text-foreground',
  },
  other_harness: {
    labelKey: 'portal.surfaceBadge.otherHarness',
    chipClass: 'border-stone-500/35 bg-stone-500/12 text-foreground',
  },
  api: {
    labelKey: 'portal.surfaceBadge.api',
    chipClass:
      'border-emerald-700/25 bg-emerald-500/10 text-emerald-900 dark:border-emerald-400/30 dark:text-emerald-300',
  },
};

export function ModelSurfaceChips({ policy }: { policy: ModelAccessPolicy }) {
  const { t } = useTranslation();
  if (policy.accessTier === 'kiki_only' || policy.supportedSurfaces.length === 0) {
    return (
      <span
        data-testid={`series-policy-${policy.accessTier}`}
        className={cn('rounded-full border px-2 py-0.5 text-[11px] font-medium', ACCESS_TIER_CHIP_CLASS[policy.accessTier])}
      >
        {t(policy.badgeKey)}
      </span>
    );
  }
  return (
    <>
      {policy.supportedSurfaces.map((surface) => {
        const meta = SURFACE_BADGE_META[surface];
        return (
          <span
            key={surface}
            data-testid={`series-surface-${surface}`}
            className={cn('rounded-full border px-2 py-0.5 text-[11px] font-medium', meta.chipClass)}
          >
            {t(meta.labelKey)}
          </span>
        );
      })}
    </>
  );
}

export function PersonalModelQuotaList({
  quotas,
  nowMs,
  showKeyName = false,
  compact = false,
  currencyCode,
  testId,
  className,
}: {
  quotas: PortalPersonalModelQuota[];
  nowMs: number;
  showKeyName?: boolean;
  compact?: boolean;
  currencyCode?: string;
  testId?: string;
  className?: string;
}) {
  const { t, i18n } = useTranslation();

  if (!quotas.length) return null;

  const formatDimText = (dim: PersonalQuotaDimension) => {
    if (dim.kind === 'tokens') {
      return `${formatQuotaCompactNumber(dim.used)} / ${formatQuotaCompactNumber(dim.limit)} ${t('portal.personalQuota.tokensUnit')}`;
    }
    if (dim.kind === 'requests') {
      return `${formatQuotaCompactNumber(dim.used)} / ${formatQuotaCompactNumber(dim.limit)} ${t('portal.personalQuota.requestsUnit')}`;
    }
    const unit = currencyCode || 'USD';
    return `${formatQuotaAmount(dim.used, unit, t, i18n.language)} / ${formatQuotaAmount(dim.limit, unit, t, i18n.language)}`;
  };

  return (
    <div
      data-testid={testId}
      className={cn(
        'w-full space-y-2 text-left',
        compact ? 'mt-2 max-w-[280px]' : 'pt-0.5',
        className
      )}
    >
      {quotas.map((quota, idx) => {
        const dims = getPersonalQuotaDimensions(quota);
        if (!dims.length) return null;
        const worstDim = dims.reduce((acc, cur) => (cur.ratio > acc.ratio ? cur : acc), dims[0]);
        const isExhausted = dims.some((d) => d.exhausted);
        const isWarning = !isExhausted && dims.some((d) => d.warning);
        const topPct = Math.max(0, Math.round(worstDim.ratio * 100));
        const pctDisplay = topPct > 999 ? '>999%' : `${topPct}%`;
        const resetLabel = formatPersonalQuotaResetLabel(quota, nowMs, i18n.language, t);
        const boostLabel = formatPersonalQuotaBoostLabel(quota.boostExpiresAt, nowMs, i18n.language, t);
        const ruleTitle = quota.label?.trim() || t('portal.personalQuota.title');

        return (
          <div
            key={`${quota.keyID}-${quota.label}-${quota.periodType}-${quota.periodUnit}-${idx}`}
            data-testid='personal-quota-rule'
            className={cn(
              'rounded-lg border px-3 py-2 text-left transition-colors',
              compact && 'px-2.5 py-1.5',
              isExhausted
                ? 'border-destructive/30 bg-destructive/5'
                : isWarning
                  ? 'border-amber-500/35 bg-amber-500/8'
                  : 'border-border/65 bg-secondary/45'
            )}
          >
            <div className='flex flex-wrap items-baseline justify-between gap-x-2 gap-y-0.5'>
              <div className='flex min-w-0 flex-wrap items-center gap-1.5'>
                <span className='text-foreground truncate text-[11px] font-medium'>{ruleTitle}</span>
                {showKeyName && quota.keyName && (
                  <span className='border-border/75 bg-background/80 text-muted-foreground max-w-[110px] truncate rounded border px-1.5 py-0 font-mono text-[10px]'>
                    {quota.keyName}
                  </span>
                )}
              </div>
              <span
                className={cn(
                  'shrink-0 font-mono text-[11px] tabular-nums',
                  isExhausted
                    ? 'text-destructive font-semibold'
                    : isWarning
                      ? 'font-medium text-amber-800 dark:text-amber-300'
                      : 'text-muted-foreground font-medium'
                )}
              >
                {pctDisplay}
                {isExhausted ? ` · ${t('portal.personalQuota.exhausted')}` : ''}
              </span>
            </div>

            <div className='mt-1.5 space-y-1.5'>
              {dims.map((dim) => {
                const fillPct = Math.max(0, Math.min(100, dim.ratio * 100));
                const barClass = dim.exhausted
                  ? 'bg-destructive'
                  : dim.warning
                    ? 'bg-amber-500'
                    : 'bg-emerald-600 dark:bg-emerald-500';
                const dimPct = Math.max(0, Math.round(dim.ratio * 100));
                return (
                  <div key={dim.kind} className='space-y-1'>
                    <div className='flex items-baseline justify-between gap-2 font-mono text-xs tabular-nums'>
                      <span
                        className={cn(
                          'truncate',
                          dim.exhausted
                            ? 'text-destructive font-semibold'
                            : dim.warning
                              ? 'font-medium text-amber-900 dark:text-amber-200'
                              : 'text-foreground font-medium'
                        )}
                      >
                        {formatDimText(dim)}
                      </span>
                      {dims.length > 1 && (
                        <span className='text-muted-foreground shrink-0 text-[10px]'>
                          {dimPct > 999 ? '>999%' : `${dimPct}%`}
                        </span>
                      )}
                    </div>
                    <div className='bg-background/85 dark:bg-muted/80 h-1.5 w-full overflow-hidden rounded-full'>
                      <div
                        className={cn('h-full rounded-full transition-all duration-300', barClass)}
                        style={{ width: `${fillPct}%` }}
                      />
                    </div>
                  </div>
                );
              })}
            </div>

            <div className='text-muted-foreground mt-1.5 space-y-0.5 text-[11px] leading-snug tabular-nums'>
              <div>{resetLabel}</div>
              {boostLabel && (
                <div className='text-primary/90 font-medium' data-testid='personal-quota-boost'>
                  {boostLabel}
                </div>
              )}
            </div>
          </div>
        );
      })}
    </div>
  );
}

function SeriesRow({
  item,
  modelMap,
  personalQuotas,
  showKeyName,
  currencyCode,
  nowMs,
  showSpecChips,
}: {
  item: PortalSeriesQuota;
  modelMap?: Map<string, PortalModel>;
  personalQuotas: PortalPersonalModelQuota[];
  showKeyName: boolean;
  currencyCode?: string;
  nowMs: number;
  showSpecChips: boolean;
}) {
  const { t } = useTranslation();
  const [copiedID, setCopiedID] = useState<string | null>(null);
  const statusMeta = AVAILABILITY_META[item.availability] || AVAILABILITY_META.unknown;
  const barWindows = toQuotaBarWindows(item.windows, nowMs);
  const matchedPersonalQuotas = useMemo(
    () => matchPersonalQuotasForSeries(item.models, personalQuotas),
    [item.models, personalQuotas]
  );
  const rawApiFormats = resolveSeriesRawApiFormats(item, modelMap);
  const formatLabels = resolveSeriesWireFormatLabels(item, modelMap);
  const firstModelType = modelMap ? item.models.map((mid) => modelMap.get(mid)?.type).find(Boolean) : undefined;
  const policy = deriveModelAccessPolicy([item.slug, ...item.models], rawApiFormats, firstModelType);
  const contextSpec = showSpecChips ? extractSeriesContextBadge(item, modelMap) : null;

  async function copyModelID(modelID: string) {
    try {
      await navigator.clipboard.writeText(modelID);
      setCopiedID(modelID);
      toast.success(t('portal.copied'));
      setTimeout(() => setCopiedID((prev) => (prev === modelID ? null : prev)), 1800);
    } catch {
      toast.error(t('portal.copyFailed'));
    }
  }

  return (
    <div
      data-testid={`series-row-${item.slug}`}
      className='grid gap-4 py-4 transition-colors md:grid-cols-[minmax(0,1fr)_minmax(260px,340px)] md:items-start md:gap-8'
    >
      {/* Left / Main: Series Identity, Model IDs, Live AxonHub apiFormats & Access Policy Chips */}
      <div className='min-w-0 space-y-2'>
        <div className='flex flex-wrap items-baseline gap-x-2.5 gap-y-1'>
          <h3 className='text-foreground text-[15px] leading-[1.35] font-semibold'>{item.title}</h3>
          {item.badge && (
            <span className='bg-secondary text-secondary-foreground rounded-full px-2 py-0.5 text-[11px] font-medium'>
              {item.badge}
            </span>
          )}
          {item.subtitle && <span className='text-muted-foreground text-xs'>{item.subtitle}</span>}
        </div>

        <div className='flex flex-wrap items-center gap-1.5'>
          {item.models.map((mid) => {
            const isCopied = copiedID === mid;
            return (
              <button
                key={mid}
                type='button'
                onClick={() => void copyModelID(mid)}
                title={t('portal.clickToCopyModel')}
                className='bg-secondary/70 text-foreground hover:bg-accent inline-flex min-h-7 items-center gap-1 rounded px-2 py-0.5 font-mono text-xs transition-colors'
              >
                <span>{mid}</span>
                {isCopied ? (
                  <Check className='text-primary size-3 shrink-0' aria-hidden='true' />
                ) : (
                  <Copy className='text-muted-foreground size-3 shrink-0' aria-hidden='true' />
                )}
              </button>
            );
          })}
          {contextSpec && (
            <span className='border-border/70 text-muted-foreground rounded border px-1.5 py-0.5 font-mono text-[11px] tabular-nums'>
              {contextSpec}
            </span>
          )}
          {formatLabels.map((fmtLabel) => (
            <span
              key={fmtLabel}
              data-testid={`series-format-${item.slug}`}
              className='border-border/80 bg-background text-muted-foreground rounded border px-1.5 py-0.5 font-mono text-[11px]'
            >
              {fmtLabel}
            </span>
          ))}
          <ModelSurfaceChips policy={policy} />
        </div>

        {item.whenToUse && (
          <p className='text-muted-foreground line-clamp-2 max-w-[38ic] text-sm leading-[1.6]'>{item.whenToUse}</p>
        )}
      </div>

      {/* Right: Cropped Availability, Expected Quota Note, Active Rolling Windows & Personal Model Quotas */}
      <div className='flex min-w-0 flex-col gap-2 md:items-end md:text-right'>
        <div className='inline-flex items-center gap-1.5 text-xs font-medium'>
          <span className={cn('size-2 rounded-full', statusMeta.dotClass)} aria-hidden='true' />
          <span className={statusMeta.textClass}>{t(statusMeta.labelKey)}</span>
        </div>

        {item.expectedQuota && (
          <p className='text-muted-foreground max-w-[32ch] text-xs leading-relaxed tabular-nums md:text-right'>
            {item.expectedQuota}
          </p>
        )}

        {barWindows.length > 0 && (
          <div className='pt-0.5' data-testid={`series-windows-${item.slug}`}>
            <QuotaWindowBars windows={barWindows} mode='remaining' tone='single-hue' showReset nowMs={nowMs} />
          </div>
        )}

        {matchedPersonalQuotas.length > 0 && (
          <PersonalModelQuotaList
            quotas={matchedPersonalQuotas}
            nowMs={nowMs}
            showKeyName={showKeyName}
            currencyCode={currencyCode}
            testId={`personal-model-quotas-${item.slug}`}
          />
        )}
      </div>
    </div>
  );
}

export function PoolQuotaLedger({
  series,
  modelMap,
  personalQuotas = [],
  currencyCode,
  groupMode = 'family',
  showSpecChips = true,
  className,
}: PoolQuotaLedgerProps) {
  const { t } = useTranslation();
  const nowMs = useSharedMinuteNow(true);

  const groups = useMemo(() => groupModelSeries(series, groupMode, modelMap), [series, groupMode, modelMap]);
  const hasMultipleQuotaKeys = useMemo(() => {
    const keyIds = new Set(personalQuotas.map((q) => q.keyID));
    return keyIds.size > 1;
  }, [personalQuotas]);

  if (!series.length) {
    return (
      <div className='border-border/70 border-y py-10 text-center'>
        <p className='text-muted-foreground text-sm'>{t('portal.noSeriesAvailable')}</p>
      </div>
    );
  }

  return (
    <div className={cn('space-y-8', className)}>
      {groups.map((grp) => (
        <section key={grp.key} data-testid={`model-group-${grp.key}`} className='space-y-2.5'>
          {grp.labelKey && (
            <div className='flex items-center gap-2'>
              <h2 className='text-foreground text-xs font-semibold tracking-wide uppercase'>{t(grp.labelKey)}</h2>
              <span className='bg-secondary text-muted-foreground rounded-full px-2 py-0.5 font-mono text-[11px] tabular-nums'>
                {grp.items.length}
              </span>
            </div>
          )}
          <div className='border-border/70 divide-border/60 divide-y border-y'>
            {grp.items.map((item) => (
              <SeriesRow
                key={item.slug}
                item={item}
                modelMap={modelMap}
                personalQuotas={personalQuotas}
                showKeyName={hasMultipleQuotaKeys}
                currencyCode={currencyCode}
                nowMs={nowMs}
                showSpecChips={showSpecChips}
              />
            ))}
          </div>
        </section>
      ))}
    </div>
  );
}
