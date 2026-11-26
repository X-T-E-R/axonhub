import { useEffect, useMemo, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { QuotaWindowBars } from '@/components/quota-window-bars';
import { cn } from '@/lib/utils';
import type { PortalModel, PortalSeriesQuota } from './data';
import {
  deriveModelAccessPolicy,
  extractSeriesContextBadge,
  groupModelSeries,
  resolveSeriesRawApiFormats,
  resolveSeriesWireFormatLabels,
  toQuotaBarWindows,
  type ModelAccessPolicy,
  type ModelAccessTier,
  type ModelGroupMode,
  type PortalHarnessSurface,
} from './portal-helpers';

interface PoolQuotaLedgerProps {
  series: PortalSeriesQuota[];
  modelMap?: Map<string, PortalModel>;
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

function SeriesRow({
  item,
  modelMap,
  nowMs,
  showSpecChips,
}: {
  item: PortalSeriesQuota;
  modelMap?: Map<string, PortalModel>;
  nowMs: number;
  showSpecChips: boolean;
}) {
  const { t } = useTranslation();
  const [copiedID, setCopiedID] = useState<string | null>(null);
  const statusMeta = AVAILABILITY_META[item.availability] || AVAILABILITY_META.unknown;
  const barWindows = toQuotaBarWindows(item.windows, nowMs);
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
      className='grid gap-4 py-4 transition-colors md:grid-cols-[minmax(0,1fr)_minmax(240px,310px)] md:items-start md:gap-8'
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

      {/* Right: Cropped Availability, Expected Quota Note, Active Rolling Windows Only */}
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
      </div>
    </div>
  );
}

export function PoolQuotaLedger({
  series,
  modelMap,
  groupMode = 'family',
  showSpecChips = true,
  className,
}: PoolQuotaLedgerProps) {
  const { t } = useTranslation();
  const [nowMs, setNowMs] = useState(() => Date.now());

  useEffect(() => {
    const timer = setInterval(() => setNowMs(Date.now()), 60_000);
    return () => clearInterval(timer);
  }, []);

  const groups = useMemo(() => groupModelSeries(series, groupMode, modelMap), [series, groupMode, modelMap]);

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
              <SeriesRow key={item.slug} item={item} modelMap={modelMap} nowMs={nowMs} showSpecChips={showSpecChips} />
            ))}
          </div>
        </section>
      ))}
    </div>
  );
}
