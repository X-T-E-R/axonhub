import { Link } from '@tanstack/react-router';
import { ArrowRight, ArrowUpRight, Bell, Layers, MessageSquareWarning } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import {
  CONTENT_QUERY,
  KEYS_QUERY,
  POOL_QUOTAS_QUERY,
  SKILLS_QUERY,
  SUBSCRIPTION_QUERY,
  type PortalContent,
  type PortalKey,
  type PortalSeriesQuota,
  type PortalSkillItem,
  type PortalSubscriptionView,
  usePortalCurrency,
  usePortalQuery,
} from './data';
import { PortalEmpty, PortalError, usePortalGroup } from './layout';
import { usePortalFeedback } from './feedback-dialog';
import { OnboardingSpine } from './onboarding-spine';
import { PortalTipsPanel } from './portal-tips-panel';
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
  const { openFeedback } = usePortalFeedback();
  const group = usePortalGroup();

  const content = usePortalQuery<{ content: PortalContent }>('content', CONTENT_QUERY);
  const subscription = usePortalQuery<{ subscription: PortalSubscriptionView }>(
    'subscription',
    SUBSCRIPTION_QUERY,
    { projectID: group?.id },
    !!group?.callable
  );
  const keysQuery = usePortalQuery<{ keys: { items: PortalKey[] } }>(
    'keys',
    KEYS_QUERY,
    { projectID: group?.id, first: 20 },
    !!group?.member
  );
  const poolQuotas = usePortalQuery<{ poolQuotas: PortalSeriesQuota[] }>(
    'pool-quotas',
    POOL_QUOTAS_QUERY,
    { projectID: group?.id },
    !!group?.member
  );
  const skillsQuery = usePortalQuery<{ skills: PortalSkillItem[] }>('skills', SKILLS_QUERY, {}, true);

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
  const seriesList = poolQuotas.data?.poolQuotas ?? [];
  const curatedSeries = seriesList.filter((s) => !s.autoDiscovered);
  const leadModels = (curatedSeries.length ? curatedSeries : seriesList)
    .slice(0, 2)
    .map((s) => s.title)
    .join(' / ');
  const skills = skillsQuery.data?.skills ?? [];

  return (
    <div className='space-y-9 pb-8'>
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

      {/* Section 1 (Primary Stage): Orientation Strip + Dual-Client (Kiki / OpenAI Codex) 3-Step Spine */}
      <OnboardingSpine
        projectID={group.id}
        callable={group.callable}
        onboarding={content.data?.content.onboarding}
        guides={content.data?.content.guides}
        subscription={subscription.data?.subscription}
        subscriptionLoading={subscription.isLoading}
        subscriptionError={subscription.error instanceof Error ? subscription.error : null}
        keys={keysQuery.data?.keys.items ?? []}
        hideSkillsHint
        hideWechatInline
      />

      {/* Section 2 (Bounded Two-Column Workspace): Featured Skills Spotlight + Structured Practical Tips */}
      <div className='grid gap-6 lg:grid-cols-2 lg:items-stretch'>
        <SkillsSpotlight skills={skills} />
        <PortalTipsPanel
          wechatSteps={content.data?.content.onboarding.wechatSteps ?? []}
          guides={content.data?.content.guides ?? []}
        />
      </div>

      {/* Section 3 (Clean Bounded Closing Strip): Models Pool Directory Entry -> /portal/models */}
      <section
        aria-label={t('portal.modelSeriesHeading')}
        data-testid='portal-models-entry-bar'
        className='border-border/75 bg-secondary/45 flex flex-col gap-3 rounded-xl border px-5 py-4 sm:flex-row sm:items-center sm:justify-between'
      >
        <div className='flex min-w-0 items-center gap-3'>
          <span className='bg-background border-border/70 flex size-9 shrink-0 items-center justify-center rounded-lg border'>
            <Layers className='text-primary size-4' aria-hidden='true' />
          </span>
          <div className='min-w-0 space-y-0.5'>
            <p className='text-foreground text-sm font-semibold'>
              {t('portal.modelsEntrySummary', { count: curatedSeries.length || seriesList.length || 9 })}
            </p>
            {leadModels && (
              <p className='text-muted-foreground truncate text-xs'>
                {t('portal.modelsEntryLeads', { models: leadModels })}
              </p>
            )}
          </div>
        </div>

        <Button asChild variant='outline' className='h-10 shrink-0 px-4 text-sm font-medium'>
          <Link to='/portal/models'>
            <span>{t('portal.modelsEntryCta')}</span>
            <ArrowRight className='ml-1.5 size-4' aria-hidden='true' />
          </Link>
        </Button>
      </section>

      {/* Section 4 (Quiet Bug & Feedback Entry Strip): Opens Global Feedback Sheet */}
      <div
        data-testid='overview-feedback-bar'
        className='border-border/65 flex flex-wrap items-center justify-between gap-2 border-t pt-4 text-xs sm:text-sm'
      >
        <span className='text-muted-foreground flex items-center gap-2'>
          <MessageSquareWarning className='text-primary size-4 shrink-0' aria-hidden='true' />
          <span>{t('portal.feedback.overviewPrompt')}</span>
        </span>
        <button
          type='button'
          data-testid='overview-feedback-trigger'
          onClick={() => openFeedback()}
          className='text-primary inline-flex min-h-8 items-center gap-1 font-medium underline-offset-4 hover:underline'
        >
          <span>{t('portal.feedback.overviewCta')}</span>
          <ArrowRight className='size-3.5' aria-hidden='true' />
        </button>
      </div>
    </div>
  );
}
