import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import {
  formatCacheRate,
  formatCompactCount,
  formatCompactTokens,
  type AdminUsageDailyPoint,
  type AdminUsageMetric,
  type AdminUsageModelRow,
  type AdminUsageSummary,
} from './admin-usage-api';

interface MigrationCompareBarProps {
  summary: AdminUsageSummary;
  excludeSelfKeys: boolean;
}

export function MigrationCompareBar({ summary, excludeSelfKeys }: MigrationCompareBarProps) {
  const { t } = useTranslation();
  const [metric, setMetric] = useState<AdminUsageMetric>('totalTokens');

  const getVal = (b: AdminUsageSummary['portal']) =>
    metric === 'requests' ? b.requests : metric === 'outputTokens' ? b.outputTokens : b.totalTokens;

  const portalVal = getVal(summary.portal);
  const extVal = getVal(summary.externalRaw);
  const selfVal = excludeSelfKeys ? 0 : getVal(summary.selfRaw);
  const denom = portalVal + extVal + selfVal;

  const portalPct = denom > 0 ? (portalVal / denom) * 100 : 0;
  const extPct = denom > 0 ? (extVal / denom) * 100 : 0;
  const selfPct = denom > 0 ? (selfVal / denom) * 100 : 0;

  const fmt = (v: number) => (metric === 'requests' ? formatCompactCount(v) : formatCompactTokens(v));

  return (
    <section
      data-testid='admin-usage-migration-bar'
      aria-label={t('portal.adminUsage.migrationTitle')}
      className='border-border/75 bg-card/70 space-y-3 rounded-xl border px-4 py-3.5 sm:px-5'
    >
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <div className='min-w-0'>
          <h2 className='text-foreground text-sm font-semibold'>{t('portal.adminUsage.migrationTitle')}</h2>
          <p className='text-muted-foreground text-xs'>
            {excludeSelfKeys
              ? t('portal.adminUsage.migrationSubtitleExcluded')
              : t('portal.adminUsage.migrationSubtitleAll')}
          </p>
        </div>
        <div
          role='tablist'
          aria-label={t('portal.adminUsage.metricLabel')}
          className='bg-secondary/80 inline-flex items-center gap-0.5 rounded-lg p-0.5'
        >
          {(['totalTokens', 'outputTokens', 'requests'] as const).map((m) => (
            <button
              key={m}
              type='button'
              role='tab'
              aria-selected={metric === m}
              onClick={() => setMetric(m)}
              className={cn(
                'min-h-7 rounded-md px-2.5 text-xs font-medium transition-colors',
                metric === m ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
              )}
            >
              {t(`portal.adminUsage.metric.${m}`)}
            </button>
          ))}
        </div>
      </div>

      {/* Stacked proportion bar */}
      <div className='bg-secondary/80 flex h-3 w-full overflow-hidden rounded-full'>
        {denom === 0 ? (
          <div className='bg-muted h-full w-full' />
        ) : (
          <>
            {portalPct > 0 && (
              <div
                style={{ width: `${portalPct}%` }}
                className='bg-primary h-full transition-all duration-300'
                title={`${t('portal.adminUsage.bucketPortal')}: ${portalPct.toFixed(1)}%`}
              />
            )}
            {extPct > 0 && (
              <div
                style={{ width: `${extPct}%` }}
                className='h-full bg-amber-600/85 transition-all duration-300 dark:bg-amber-500/80'
                title={`${t('portal.adminUsage.bucketExternalRaw')}: ${extPct.toFixed(1)}%`}
              />
            )}
            {!excludeSelfKeys && selfPct > 0 && (
              <div
                style={{ width: `${selfPct}%` }}
                className='h-full bg-stone-500/75 transition-all duration-300 dark:bg-stone-400/65'
                title={`${t('portal.adminUsage.bucketSelfRaw')}: ${selfPct.toFixed(1)}%`}
              />
            )}
          </>
        )}
      </div>

      {/* Concise quantitative legend */}
      <div className='flex flex-wrap items-center gap-x-6 gap-y-1.5 text-xs tabular-nums'>
        <div className='flex items-center gap-2'>
          <span className='bg-primary size-2.5 shrink-0 rounded-xs' aria-hidden='true' />
          <span className='text-foreground font-medium'>{t('portal.adminUsage.bucketPortal')}</span>
          <span className='text-foreground font-mono font-semibold'>{fmt(portalVal)}</span>
          <span className='text-muted-foreground font-mono'>({portalPct.toFixed(1)}%)</span>
        </div>

        <div className='flex items-center gap-2'>
          <span className='size-2.5 shrink-0 rounded-xs bg-amber-600/85 dark:bg-amber-500/80' aria-hidden='true' />
          <span className='text-foreground font-medium'>{t('portal.adminUsage.bucketExternalRaw')}</span>
          <span className='text-foreground font-mono font-semibold'>{fmt(extVal)}</span>
          <span className='text-muted-foreground font-mono'>({extPct.toFixed(1)}%)</span>
        </div>

        {!excludeSelfKeys && (
          <div className='flex items-center gap-2'>
            <span className='size-2.5 shrink-0 rounded-xs bg-stone-500/75 dark:bg-stone-400/65' aria-hidden='true' />
            <span className='text-foreground font-medium'>{t('portal.adminUsage.bucketSelfRaw')}</span>
            <span className='text-foreground font-mono font-semibold'>{fmt(selfVal)}</span>
            <span className='text-muted-foreground font-mono'>({selfPct.toFixed(1)}%)</span>
          </div>
        )}
      </div>
    </section>
  );
}

interface DailyTrendChartProps {
  series: AdminUsageDailyPoint[];
  excludeSelfKeys: boolean;
  dailyRangeDays: number;
}

export function DailyTrendChart({ series, excludeSelfKeys, dailyRangeDays }: DailyTrendChartProps) {
  const { t } = useTranslation();
  const [metric, setMetric] = useState<AdminUsageMetric>('totalTokens');
  const [activeIndex, setActiveIndex] = useState<number | null>(null);

  const chartPoints = useMemo(() => {
    return series.map((pt) => {
      const portal =
        metric === 'requests' ? pt.portalRequests : metric === 'outputTokens' ? pt.portalOutputTokens : pt.portalTokens;
      const ext =
        metric === 'requests'
          ? pt.externalRawRequests
          : metric === 'outputTokens'
            ? pt.externalRawOutputTokens
            : pt.externalRawTokens;
      const self = excludeSelfKeys
        ? 0
        : metric === 'requests'
          ? pt.selfRawRequests
          : metric === 'outputTokens'
            ? pt.selfRawOutputTokens
            : pt.selfRawTokens;
      return {
        date: pt.date,
        shortDate: pt.date.slice(5),
        portal,
        ext,
        self,
        total: portal + ext + self,
      };
    });
  }, [series, metric, excludeSelfKeys]);

  const maxVal = useMemo(() => Math.max(1, ...chartPoints.map((p) => p.total)), [chartPoints]);
  const fmt = (v: number) => (metric === 'requests' ? formatCompactCount(v) : formatCompactTokens(v));
  const selected =
    activeIndex !== null && activeIndex < chartPoints.length
      ? chartPoints[activeIndex]
      : chartPoints[chartPoints.length - 1];
  const labelStride = chartPoints.length > 14 ? 5 : chartPoints.length > 8 ? 2 : 1;

  return (
    <section
      data-testid='admin-usage-daily-chart'
      aria-label={t('portal.adminUsage.dailyTrendTitle', { days: dailyRangeDays })}
      className='border-border/75 bg-card/60 flex flex-col gap-4 rounded-xl border p-4 sm:p-5'
    >
      <div className='flex flex-wrap items-start justify-between gap-2'>
        <div>
          <h2 className='text-foreground text-sm font-semibold'>
            {t('portal.adminUsage.dailyTrendTitle', { days: dailyRangeDays })}
          </h2>
          {selected && (
            <p className='text-muted-foreground mt-0.5 font-mono text-xs tabular-nums'>
              {selected.date} · {t('portal.adminUsage.totalShort')} {fmt(selected.total)}
              {' · '}
              {t('portal.adminUsage.portalShort')} {fmt(selected.portal)}
              {' · '}
              {t('portal.adminUsage.externalShort')} {fmt(selected.ext)}
              {!excludeSelfKeys && ` · ${t('portal.adminUsage.selfShort')} ${fmt(selected.self)}`}
            </p>
          )}
        </div>

        <div
          role='tablist'
          aria-label={t('portal.adminUsage.metricLabel')}
          className='bg-secondary/80 inline-flex items-center gap-0.5 rounded-lg p-0.5'
        >
          {(['totalTokens', 'outputTokens', 'requests'] as const).map((m) => (
            <button
              key={m}
              type='button'
              role='tab'
              aria-selected={metric === m}
              data-testid={`daily-metric-${m}`}
              onClick={() => setMetric(m)}
              className={cn(
                'min-h-7 rounded-md px-2 text-[11px] font-medium transition-colors',
                metric === m ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
              )}
            >
              {t(`portal.adminUsage.metric.${m}`)}
            </button>
          ))}
        </div>
      </div>

      {/* Stacked vertical bars with subtle guide lines */}
      <div className='relative pt-3'>
        <div className='pointer-events-none absolute inset-x-0 top-3 bottom-6 flex flex-col justify-between'>
          {[1, 0.5, 0].map((ratio) => (
            <div key={ratio} className='border-border/55 flex items-center border-b border-dashed'>
              <span className='text-muted-foreground/80 -mt-3.5 bg-transparent pr-1 font-mono text-[10px] tabular-nums'>
                {ratio === 0 ? '0' : fmt(Math.round(maxVal * ratio))}
              </span>
            </div>
          ))}
        </div>

        <div className='relative z-10 flex h-56 items-end gap-1.5 pl-10 sm:gap-2 lg:h-64'>
          {chartPoints.map((pt, idx) => {
            const totalPct = pt.total > 0 ? Math.max(3, (pt.total / maxVal) * 100) : 0;
            const portalRatio = pt.total > 0 ? (pt.portal / pt.total) * 100 : 0;
            const extRatio = pt.total > 0 ? (pt.ext / pt.total) * 100 : 0;
            const selfRatio = pt.total > 0 ? (pt.self / pt.total) * 100 : 0;
            const isHovered = activeIndex === idx;
            const showLabel = idx % labelStride === 0 || idx === chartPoints.length - 1;

            return (
              <button
                key={pt.date}
                type='button'
                onMouseEnter={() => setActiveIndex(idx)}
                onFocus={() => setActiveIndex(idx)}
                onClick={() => setActiveIndex(idx)}
                aria-label={`${pt.date}: ${fmt(pt.total)}`}
                className='group flex h-full min-w-0 flex-1 flex-col items-center justify-end gap-1.5 focus:outline-none'
              >
                <div className='flex w-full flex-1 items-end justify-center'>
                  <div
                    style={{ height: `${totalPct}%` }}
                    className={cn(
                      'flex w-full max-w-9 flex-col-reverse overflow-hidden rounded-t-sm transition-all duration-200',
                      pt.total === 0 ? 'bg-border/40 h-[2px]' : '',
                      isHovered ? 'ring-primary/50 ring-2 ring-offset-1' : 'group-hover:opacity-90'
                    )}
                  >
                    {pt.portal > 0 && <div style={{ height: `${portalRatio}%` }} className='bg-primary w-full' />}
                    {pt.ext > 0 && (
                      <div style={{ height: `${extRatio}%` }} className='w-full bg-amber-600/85 dark:bg-amber-500/80' />
                    )}
                    {!excludeSelfKeys && pt.self > 0 && (
                      <div style={{ height: `${selfRatio}%` }} className='w-full bg-stone-500/75 dark:bg-stone-400/65' />
                    )}
                  </div>
                </div>
                <span
                  className={cn(
                    'h-4 font-mono text-[10px] tabular-nums transition-colors',
                    isHovered ? 'text-foreground font-semibold' : 'text-muted-foreground',
                    !showLabel && 'opacity-0'
                  )}
                >
                  {pt.shortDate}
                </span>
              </button>
            );
          })}
        </div>
      </div>

      <div className='text-muted-foreground flex flex-wrap items-center gap-4 text-[11px]'>
        <span className='inline-flex items-center gap-1.5'>
          <span className='bg-primary size-2 rounded-xs' aria-hidden='true' />
          {t('portal.adminUsage.bucketPortal')}
        </span>
        <span className='inline-flex items-center gap-1.5'>
          <span className='size-2 rounded-xs bg-amber-600/85 dark:bg-amber-500/80' aria-hidden='true' />
          {t('portal.adminUsage.bucketExternalRaw')}
        </span>
        {!excludeSelfKeys && (
          <span className='inline-flex items-center gap-1.5'>
            <span className='size-2 rounded-xs bg-stone-500/75 dark:bg-stone-400/65' aria-hidden='true' />
            {t('portal.adminUsage.bucketSelfRaw')}
          </span>
        )}
      </div>
    </section>
  );
}

interface ModelConsumptionListProps {
  models: AdminUsageModelRow[];
  onSelectModel?: (modelId: string) => void;
}

export function ModelConsumptionList({ models, onSelectModel }: ModelConsumptionListProps) {
  const { t } = useTranslation();
  const [showAll, setShowAll] = useState(false);
  const grandTotal = useMemo(() => models.reduce((acc, m) => acc + m.totalTokens, 0), [models]);
  const maxTotal = useMemo(() => Math.max(1, ...models.map((m) => m.totalTokens)), [models]);
  const visible = showAll ? models : models.slice(0, 7);

  return (
    <section
      data-testid='admin-usage-model-leaderboard'
      aria-label={t('portal.adminUsage.modelLeaderboardTitle')}
      className='border-border/75 bg-card/60 flex flex-col justify-between gap-3 rounded-xl border p-4 sm:p-5'
    >
      <div className='flex items-baseline justify-between gap-2'>
        <h2 className='text-foreground text-sm font-semibold'>{t('portal.adminUsage.modelLeaderboardTitle')}</h2>
        <span className='text-muted-foreground font-mono text-xs tabular-nums'>
          {t('portal.adminUsage.modelCount', { count: models.length })}
        </span>
      </div>

      {models.length === 0 ? (
        <p className='text-muted-foreground py-8 text-center text-xs'>{t('portal.adminUsage.noModelUsage')}</p>
      ) : (
        <div className='space-y-2.5'>
          {visible.map((m) => {
            const sharePct = grandTotal > 0 ? (m.totalTokens / grandTotal) * 100 : 0;
            const barPct = Math.max(2, (m.totalTokens / maxTotal) * 100);
            return (
              <button
                key={m.modelId}
                type='button'
                onClick={() => onSelectModel?.(m.modelId)}
                title={t('portal.adminUsage.clickModelToFilter')}
                className='hover:bg-secondary/50 block w-full rounded-md px-1.5 py-1 text-left transition-colors'
              >
                <div className='flex items-baseline justify-between gap-2 text-xs'>
                  <span className='text-foreground truncate font-mono font-medium'>{m.modelId}</span>
                  <span className='text-foreground shrink-0 font-mono font-semibold tabular-nums'>
                    {formatCompactTokens(m.totalTokens)}
                  </span>
                </div>
                <div className='bg-secondary/80 mt-1 h-1.5 w-full overflow-hidden rounded-full'>
                  <div style={{ width: `${barPct}%` }} className='bg-primary/85 h-full rounded-full' />
                </div>
                <div className='text-muted-foreground mt-1 flex items-center justify-between gap-2 font-mono text-[11px] tabular-nums'>
                  <span>
                    {t('portal.adminUsage.outputShort')} {formatCompactTokens(m.outputTokens)} ·{' '}
                    {formatCompactCount(m.requests)} {t('portal.adminUsage.reqUnit')}
                  </span>
                  <span>
                    {sharePct.toFixed(1)}% · {t('portal.adminUsage.cacheShort')} {formatCacheRate(m.cacheHitRate)}
                  </span>
                </div>
              </button>
            );
          })}
        </div>
      )}

      {models.length > 7 && (
        <button
          type='button'
          onClick={() => setShowAll((prev) => !prev)}
          className='text-primary self-start text-xs font-medium underline-offset-4 hover:underline'
        >
          {showAll
            ? t('portal.adminUsage.collapseModels')
            : t('portal.adminUsage.showAllModels', { count: models.length })}
        </button>
      )}
    </section>
  );
}
