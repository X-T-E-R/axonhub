import { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { ArrowUpRight, Bell } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Skeleton } from '@/components/ui/skeleton';
import { TimePeriodSelector, type TimePeriod } from '@/components/time-period-selector';
import {
  CONTENT_QUERY,
  DASHBOARD_QUERY,
  POOL_QUOTAS_QUERY,
  SKILLS_QUERY,
  SUBSCRIPTION_QUERY,
  type PortalContent,
  type PortalDashboard,
  type PortalKey,
  type PortalSeriesQuota,
  type PortalSkillItem,
  type PortalSubscriptionView,
  usePortalCurrency,
  usePortalQuery,
} from './data';
import { PortalEmpty, PortalError, usePortalGroup } from './layout';
import { OnboardingSpine } from './onboarding-spine';
import { PoolQuotaLedger } from './pool-quota-ledger';
import { SkillsSpotlight } from './skills-spotlight';

export function KeyQuota({ item }: { item: PortalKey }) {
  const { t, i18n } = useTranslation();
  const currency = usePortalCurrency();
  const money = (value: string) =>
    t('currencies.format', { val: Number(value), currency, locale: i18n.language === 'zh' ? 'zh-CN' : 'en-US', minimumFractionDigits: 6 });
  const quotas = item.quotas.filter((q) => q.active && (q.requests !== null || q.totalTokens !== null || q.cost !== null));
  return quotas.length ? (
    <div className='space-y-1.5 text-xs'>
      {quotas.map((q) => (
        <div key={q.profileName} className='space-y-1 font-mono tabular-nums'>
          {q.requests !== null && (
            <p>
              {t('portal.requests')}: {q.usedRequests.toLocaleString()} / {q.requests.toLocaleString()}
            </p>
          )}
          {q.totalTokens !== null && (
            <p>
              Token: {q.usedTokens.toLocaleString()} / {q.totalTokens.toLocaleString()}
            </p>
          )}
          {q.cost !== null && (
            <p>
              {t('portal.cost')}: {money(q.usedCost)} / {money(q.cost)}
            </p>
          )}
        </div>
      ))}
    </div>
  ) : (
    <span className='text-muted-foreground text-xs'>{t('portal.noQuota')}</span>
  );
}

export default function PortalOverview() {
  const { t } = useTranslation();
  const group = usePortalGroup();
  const [timePeriod, setTimePeriod] = useState<TimePeriod>('month');
  const period = timePeriod === 'allTime' ? 'all' : timePeriod === 'day' ? 'today' : timePeriod;

  const content = usePortalQuery<{ content: PortalContent }>('content', CONTENT_QUERY);
  const subscription = usePortalQuery<{ subscription: PortalSubscriptionView }>(
    'subscription',
    SUBSCRIPTION_QUERY,
    { projectID: group?.id },
    !!group?.callable
  );
  const poolQuotas = usePortalQuery<{ poolQuotas: PortalSeriesQuota[] }>(
    'pool-quotas',
    POOL_QUOTAS_QUERY,
    { projectID: group?.id },
    !!group?.member
  );
  const skillsQuery = usePortalQuery<{ skills: PortalSkillItem[] }>('skills', SKILLS_QUERY, {}, true);
  const stats = usePortalQuery<{ dashboard: PortalDashboard }>(
    'dashboard',
    DASHBOARD_QUERY,
    { projectID: group?.id, period },
    !!group
  );

  if (!group) return <PortalEmpty title={t('portal.noGroups')} description={t('portal.noGroupsHelp')} />;

  if (content.error && poolQuotas.error) {
    return (
      <PortalError
        error={content.error || poolQuotas.error}
        retry={() => {
          void content.refetch();
          void poolQuotas.refetch();
        }}
      />
    );
  }

  const pinnedAnnouncements = (content.data?.content.announcements ?? []).filter((a) => a.pinned);
  const dash = stats.data?.dashboard;
  const successRate = dash && dash.requests > 0 ? ((dash.successfulRequests / dash.requests) * 100).toFixed(1) : null;

  return (
    <div className='space-y-12'>
      {/* Pinned Announcement Hairline Strip (only when published & pinned) */}
      {pinnedAnnouncements.length > 0 && (
        <div className='border-border/70 space-y-2 border-b pb-4'>
          {pinnedAnnouncements.map((item) => (
            <Link
              key={item.slug}
              to='/portal/guides'
              search={{ doc: item.slug }}
              className='text-foreground hover:text-primary flex items-center justify-between gap-3 py-1 text-sm transition-colors'
            >
              <span className='flex min-w-0 items-center gap-2'>
                <Bell className='text-primary size-4 shrink-0' aria-hidden='true' />
                <span className='truncate font-medium'>{item.title}</span>
              </span>
              <ArrowUpRight className='text-muted-foreground size-4 shrink-0' aria-hidden='true' />
            </Link>
          ))}
        </div>
      )}

      {/* Primary Protagonist: 3-Step Kiki Onboarding & Dynamic Subscription Spine */}
      <OnboardingSpine
        projectID={group.id}
        callable={group.callable}
        onboarding={content.data?.content.onboarding}
        guides={content.data?.content.guides}
        subscription={subscription.data?.subscription}
        subscriptionLoading={subscription.isLoading}
        subscriptionError={subscription.error instanceof Error ? subscription.error : null}
        hideSkillsHint={(skillsQuery.data?.skills.length ?? 0) > 0}
      />

      {/* Warm Inset Editorial Skills Spotlight (Featured AIGC Detector, SCI Search, Writing & Media) */}
      <SkillsSpotlight skills={skillsQuery.data?.skills ?? []} />

      {/* Dynamic Model Series Guide & Cropped Quota Ledger */}
      <section aria-labelledby='portal-quotas-heading' className='space-y-4'>
        <div className='flex flex-wrap items-end justify-between gap-3'>
          <div className='space-y-1'>
            <h2 id='portal-quotas-heading' className='text-foreground text-xl leading-[1.3] font-semibold'>
              {t('portal.modelSeriesHeading')}
            </h2>
            <p className='text-muted-foreground max-w-[38ic] text-sm leading-relaxed'>{t('portal.modelSeriesSubtitle')}</p>
          </div>
          <Link
            to='/portal/models'
            className='text-primary inline-flex min-h-9 items-center gap-1 text-sm font-medium underline-offset-4 hover:underline'
          >
            <span>{t('portal.viewAllModels')}</span>
            <ArrowUpRight className='size-4' aria-hidden='true' />
          </Link>
        </div>

        {poolQuotas.isLoading ? (
          <div className='space-y-3'>
            {[0, 1, 2, 3].map((i) => (
              <Skeleton key={i} className='h-20 w-full' />
            ))}
          </div>
        ) : poolQuotas.error ? (
          <PortalError error={poolQuotas.error} retry={() => void poolQuotas.refetch()} />
        ) : (
          <PoolQuotaLedger series={poolQuotas.data?.poolQuotas ?? []} />
        )}

        {/* Restrained Editorial Addendum: Cloud-Managed Multimodal Media Plugins */}
        <div
          data-testid='portal-multimodal-media-note'
          className='border-border/60 flex flex-col justify-between gap-2 border-b pb-5 sm:flex-row sm:items-baseline sm:gap-6'
        >
          <div className='min-w-0 space-y-1'>
            <p className='text-foreground text-sm font-medium'>{t('portal.multimodalMediaTitle')}</p>
            <p className='text-muted-foreground max-w-[44ic] text-xs leading-relaxed sm:text-sm'>
              {t('portal.multimodalMediaDesc')}
            </p>
          </div>
          <Link
            to='/portal/skills'
            className='text-primary inline-flex min-h-8 shrink-0 items-center gap-1 text-xs font-medium underline-offset-4 hover:underline sm:text-sm'
          >
            <span>{t('portal.browseSkills')}</span>
            <ArrowUpRight className='size-3.5' aria-hidden='true' />
          </Link>
        </div>
      </section>

      {/* Quiet Personal Activity Summary Strip (No 4-Card KPI Wall) */}
      <section aria-labelledby='portal-activity-heading' className='space-y-4'>
        <div className='flex flex-wrap items-center justify-between gap-3'>
          <h2 id='portal-activity-heading' className='text-foreground text-base font-semibold'>
            {t('portal.personalActivity')}
          </h2>
          <TimePeriodSelector value={timePeriod} onChange={setTimePeriod} />
        </div>

        {stats.isLoading ? (
          <Skeleton className='h-20 w-full' />
        ) : dash ? (
          <dl className='bg-secondary/55 grid grid-cols-2 gap-x-6 gap-y-4 rounded-xl px-5 py-4 sm:grid-cols-4'>
            <div className='space-y-1'>
              <dt className='text-muted-foreground text-xs'>{t('portal.requests')}</dt>
              <dd className='text-foreground font-mono text-lg font-semibold tabular-nums'>{dash.requests.toLocaleString()}</dd>
            </div>
            <div className='space-y-1'>
              <dt className='text-muted-foreground text-xs'>{t('dashboard.cards.successRate')}</dt>
              <dd className='text-foreground font-mono text-lg font-semibold tabular-nums'>
                {successRate !== null ? `${successRate}%` : '—'}
              </dd>
            </div>
            <div className='space-y-1'>
              <dt className='text-muted-foreground text-xs'>{t('portal.input')} Token</dt>
              <dd className='text-foreground font-mono text-lg font-semibold tabular-nums'>{dash.inputTokens.toLocaleString()}</dd>
            </div>
            <div className='space-y-1'>
              <dt className='text-muted-foreground text-xs'>{t('portal.output')} Token</dt>
              <dd className='text-foreground font-mono text-lg font-semibold tabular-nums'>{dash.outputTokens.toLocaleString()}</dd>
            </div>
          </dl>
        ) : null}
      </section>
    </div>
  );
}
