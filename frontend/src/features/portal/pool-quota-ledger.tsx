import { useEffect, useMemo, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { QuotaWindowBars } from '@/components/quota-window-bars';
import { cn } from '@/lib/utils';
import type { PortalSeriesQuota } from './data';
import {
  deriveSeriesCapabilities,
  extractSeriesContextBadge,
  groupModelSeries,
  toQuotaBarWindows,
  type ModelCapabilityTag,
  type ModelGroupMode,
} from './portal-helpers';

interface PoolQuotaLedgerProps {
  series: PortalSeriesQuota[];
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

const CAPABILITY_LABEL_KEY: Record<ModelCapabilityTag, string> = {
  daily: 'portal.capabilityDaily',
  multimodal: 'portal.capabilityMultimodal',
  reasoning: 'portal.capabilityReasoning',
  coding: 'portal.capabilityCoding',
  long_context: 'portal.capabilityLongContext',
  fast: 'portal.capabilityFast',
};

function SeriesRow({
  item,
  nowMs,
  showSpecChips,
}: {
  item: PortalSeriesQuota;
  nowMs: number;
  showSpecChips: boolean;
}) {
  const { t } = useTranslation();
  const [copiedID, setCopiedID] = useState<string | null>(null);
  const statusMeta = AVAILABILITY_META[item.availability] || AVAILABILITY_META.unknown;
  const barWindows = toQuotaBarWindows(item.windows, nowMs);
  const contextSpec = showSpecChips ? extractSeriesContextBadge(item) : null;
  const caps = showSpecChips ? deriveSeriesCapabilities(item).slice(0, 3) : [];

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
      {/* Left / Main: Series Identity, Model IDs, Concise Usage Guide & Spec Chips */}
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
          {caps.map((cap) => (
            <span key={cap} className='text-muted-foreground text-[11px]'>
              · {t(CAPABILITY_LABEL_KEY[cap])}
            </span>
          ))}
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

        {/* Strictly render QuotaWindowBars ONLY when active, non-expired rolling windows exist */}
        {barWindows.length > 0 && (
          <div className='pt-0.5' data-testid={`series-windows-${item.slug}`}>
            <QuotaWindowBars windows={barWindows} mode='remaining' tone='single-hue' showReset nowMs={nowMs} />
          </div>
        )}
      </div>
    </div>
  );
}

export function PoolQuotaLedger({ series, groupMode = 'flat', showSpecChips = false, className }: PoolQuotaLedgerProps) {
  const { t } = useTranslation();
  const [nowMs, setNowMs] = useState(() => Date.now());

  useEffect(() => {
    const timer = setInterval(() => setNowMs(Date.now()), 60_000);
    return () => clearInterval(timer);
  }, []);

  const groups = useMemo(() => groupModelSeries(series, groupMode), [series, groupMode]);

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
              <SeriesRow key={item.slug} item={item} nowMs={nowMs} showSpecChips={showSpecChips} />
            ))}
          </div>
        </section>
      ))}
    </div>
  );
}
