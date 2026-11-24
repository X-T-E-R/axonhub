import { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ArrowUpRight,
  Check,
  ChevronDown,
  Copy,
  Download,
  ExternalLink,
  Eye,
  EyeOff,
  KeyRound,
  Link2,
  MessageSquare,
  RefreshCw,
} from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Label } from '@/components/ui/label';
import { Skeleton } from '@/components/ui/skeleton';
import { cn } from '@/lib/utils';
import {
  ROTATE_SUBSCRIPTION_MUTATION,
  fetchLatestKikiRelease,
  portalRequest,
  type PortalDocument,
  type PortalOnboardingSettings,
  type PortalOnboardingStep,
  type PortalSubscriptionView,
} from './data';
import {
  DEFAULT_KIKI_RELEASES_URL,
  buildKikiSubscribeSchemeURL,
  buildOSInstallCommand,
  cohortLabelKey,
  interpolateSubscriptionCommand,
  isSubscriptionDependentCommand,
  maskSubscriptionURL,
  resolveOSDownloads,
  type PortalOSTarget,
} from './portal-helpers';

interface OnboardingSpineProps {
  projectID: number;
  callable?: boolean;
  onboarding?: PortalOnboardingSettings;
  guides?: PortalDocument[];
  subscription?: PortalSubscriptionView;
  subscriptionLoading?: boolean;
  subscriptionError?: Error | null;
  hideSkillsHint?: boolean;
  hideWechatInline?: boolean;
}

const OS_TABS: { id: PortalOSTarget; labelKey: string }[] = [
  { id: 'windows', labelKey: 'portal.osWindows' },
  { id: 'macos', labelKey: 'portal.osMacOS' },
  { id: 'linux', labelKey: 'portal.osLinux' },
  { id: 'android', labelKey: 'portal.osAndroid' },
];

export function OnboardingSpine({
  projectID,
  callable = true,
  onboarding,
  guides = [],
  subscription,
  subscriptionLoading,
  subscriptionError,
  hideSkillsHint = false,
  hideWechatInline = false,
}: OnboardingSpineProps) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [revealSubURL, setRevealSubURL] = useState(false);
  const [copiedField, setCopiedField] = useState<string | null>(null);
  const [osTab, setOsTab] = useState<PortalOSTarget>('windows');
  const [wechatOpen, setWechatOpen] = useState(false);
  const [rotateDialogOpen, setRotateDialogOpen] = useState(false);
  const [rotateKeyToo, setRotateKeyToo] = useState(false);

  const latestReleaseQuery = useQuery({
    queryKey: ['kiki-latest-release'],
    queryFn: fetchLatestKikiRelease,
    staleTime: 5 * 60_000,
    retry: false,
  });
  const latestRelease = latestReleaseQuery.data;

  const rotateMutation = useMutation({
    mutationFn: () =>
      portalRequest<{ rotateSubscription: PortalSubscriptionView }>(ROTATE_SUBSCRIPTION_MUTATION, {
        projectID,
        rotateKey: rotateKeyToo,
      }),
    onSuccess: () => {
      setRotateDialogOpen(false);
      setRotateKeyToo(false);
      void queryClient.invalidateQueries({ queryKey: ['portal'] });
      toast.success(t('portal.subscriptionRotated'));
    },
    onError: (err: Error) => {
      toast.error(err.message || t('portal.loadError'));
    },
  });

  async function copyValue(field: string, value: string) {
    try {
      await navigator.clipboard.writeText(value);
      setCopiedField(field);
      toast.success(t('portal.copied'));
      setTimeout(() => setCopiedField((prev) => (prev === field ? null : prev)), 2000);
    } catch {
      toast.error(t('portal.copyFailed'));
    }
  }

  // Respect an explicitly saved empty quickstartSteps array instead of resurrecting defaults.
  const configuredSteps: PortalOnboardingStep[] = onboarding
    ? onboarding.quickstartSteps
    : [
        { title: t('portal.step2Title'), description: t('portal.step2Desc'), code: '' },
        { title: t('portal.step1Title'), description: t('portal.step1Desc'), code: '' },
        { title: t('portal.step3Title'), description: t('portal.step3Desc'), code: '' },
      ];

  const wechatSteps = onboarding?.wechatSteps ?? [];
  const downloads = resolveOSDownloads(onboarding?.downloads ?? [], osTab, latestRelease);
  const latestVersion = latestRelease?.version || latestRelease?.tag || '';
  const releasesURL = latestRelease?.releaseUrl || DEFAULT_KIKI_RELEASES_URL;
  const subURL = subscription?.subscriptionURL || '';
  const hasLiveSubscription = Boolean(callable && subURL);
  const displaySubURL = revealSubURL ? subURL : maskSubscriptionURL(subURL);

  // Official Kiki desktop deep-link protocol (`mode=auto` default, `mode=once` optional one-time import)
  const autoSchemeURL = hasLiveSubscription ? buildKikiSubscribeSchemeURL(subURL, 'auto') : '';
  const onceSchemeURL = hasLiveSubscription ? buildKikiSubscribeSchemeURL(subURL, 'once') : '';

  // Terminal install/subscribe commands are strictly scoped to headless Linux GPU servers.
  const isLinuxHeadless = osTab === 'linux';
  const linuxInstallCmd = hasLiveSubscription && isLinuxHeadless ? buildOSInstallCommand('linux', subURL) : '';
  const displayLinuxInstallCmd =
    hasLiveSubscription && isLinuxHeadless
      ? revealSubURL
        ? linuxInstallCmd
        : buildOSInstallCommand('linux', displaySubURL)
      : '';
  const linuxCliSubscribeCmd = hasLiveSubscription && isLinuxHeadless ? subscription?.cliCommand || `kiki space subscribe "${subURL}"` : '';
  const displayLinuxCliSubscribeCmd =
    hasLiveSubscription && isLinuxHeadless
      ? revealSubURL
        ? linuxCliSubscribeCmd
        : `kiki space subscribe "${displaySubURL}"`
      : '';

  const wechatGuide = guides.find((g) => g.slug.includes('wechat'));

  const osTipKey: Record<PortalOSTarget, string> = {
    windows: 'portal.osTipWindows',
    macos: 'portal.osTipMacOS',
    linux: 'portal.osTipLinux',
    android: 'portal.osTipAndroid',
  };

  const cohortDisplay = subscription?.cohort
    ? cohortLabelKey(subscription.cohort)
      ? t(cohortLabelKey(subscription.cohort)!)
      : subscription.cohort
    : '';

  return (
    <section aria-labelledby='portal-onboarding-heading' className='space-y-7'>
      <header className='max-w-[38ic] space-y-2.5'>
        <h1 id='portal-onboarding-heading' className='text-foreground text-2xl leading-[1.26] font-semibold tracking-normal sm:text-[28px]'>
          {onboarding?.heroTitle || t('portal.defaultHeroTitle')}
        </h1>
        {(onboarding?.heroSubtitle || t('portal.defaultHeroSubtitle')) && (
          <p className='text-muted-foreground text-sm leading-[1.7] sm:text-[15px]'>
            {onboarding?.heroSubtitle || t('portal.defaultHeroSubtitle')}
          </p>
        )}
      </header>

      {/* Focal Live Subscription Panel: Desktop-first GUI actions (zero terminal jargon) */}
      {subscriptionLoading ? (
        <div className='max-w-3xl space-y-3'>
          <Skeleton className='h-11 w-52' />
          <Skeleton className='h-14 w-full' />
        </div>
      ) : subscriptionError ? (
        <div className='bg-secondary/70 text-muted-foreground max-w-3xl rounded-xl px-4 py-3 text-sm leading-relaxed'>
          {subscriptionError.message}
        </div>
      ) : !callable ? (
        <div className='bg-secondary/70 text-muted-foreground max-w-3xl rounded-xl px-4 py-3 text-sm leading-relaxed'>
          {t('portal.noModelsHelp')}
        </div>
      ) : subscription ? (
        <div className='border-border/75 bg-card max-w-3xl space-y-4 rounded-xl border p-4 sm:p-5'>
          <div className='flex flex-wrap items-center justify-between gap-3'>
            <div className='flex flex-wrap items-center gap-2.5'>
              <Button asChild className='h-11 px-5 text-sm font-medium'>
                <a href={autoSchemeURL} data-testid='kiki-one-click-import'>
                  <ExternalLink className='mr-2 size-4' aria-hidden='true' />
                  {t('portal.oneClickImportKiki')}
                </a>
              </Button>
              <Button
                type='button'
                variant='outline'
                className='h-11 px-4 text-sm'
                data-testid='copy-subscription-link-btn'
                onClick={() => void copyValue('subUrlBtn', subscription.subscriptionURL)}
              >
                {copiedField === 'subUrlBtn' ? (
                  <Check className='mr-1.5 size-4' aria-hidden='true' />
                ) : (
                  <Link2 className='mr-1.5 size-4' aria-hidden='true' />
                )}
                {copiedField === 'subUrlBtn' ? t('portal.copied') : t('portal.copySubscriptionLinkBtn')}
              </Button>
              <Button asChild variant='ghost' className='text-muted-foreground hover:text-foreground h-11 px-3 text-sm'>
                <a href={onceSchemeURL} data-testid='kiki-one-time-import'>
                  {t('portal.oneTimeImportKiki')}
                </a>
              </Button>
              <Button
                type='button'
                variant='ghost'
                className='text-muted-foreground hover:text-foreground h-11 px-3 text-sm'
                onClick={() => setRotateDialogOpen(true)}
              >
                <RefreshCw className='mr-1.5 size-4' aria-hidden='true' />
                {t('portal.rotateSubscription')}
              </Button>
            </div>
            {cohortDisplay && (
              <span className='bg-secondary text-secondary-foreground rounded-full px-2.5 py-0.5 text-xs font-medium'>
                {cohortDisplay}
              </span>
            )}
          </div>

          <p className='text-muted-foreground max-w-[44ic] text-xs leading-relaxed'>{t('portal.subscriptionModesHint')}</p>

          <div className='space-y-1.5'>
            <div className='flex flex-wrap items-center justify-between gap-2 text-xs'>
              <span className='text-muted-foreground font-medium'>{t('portal.subscriptionLinkLabel')}</span>
              <span className='text-muted-foreground font-mono tabular-nums'>
                {t('portal.boundKeyLabel')}: {subscription.maskedKey}{' '}
                <Link to='/portal/keys' className='text-primary ml-1 underline-offset-4 hover:underline'>
                  {t('portal.manageKeys')}
                </Link>
              </span>
            </div>
            <div className='bg-secondary/75 flex items-center gap-1.5 rounded-lg px-3 py-2'>
              <code
                data-testid='subscription-url-value'
                className='text-foreground min-w-0 flex-1 font-mono text-xs break-all sm:text-[13px]'
              >
                {displaySubURL}
              </code>
              <Button
                type='button'
                variant='ghost'
                size='icon'
                className='size-9 shrink-0'
                aria-label={revealSubURL ? t('portal.hideUrl') : t('portal.revealUrl')}
                onClick={() => setRevealSubURL((v) => !v)}
              >
                {revealSubURL ? <EyeOff className='size-4' aria-hidden='true' /> : <Eye className='size-4' aria-hidden='true' />}
              </Button>
              <Button
                type='button'
                variant='ghost'
                size='icon'
                className='size-9 shrink-0'
                aria-label={t('portal.copySubscriptionUrl')}
                onClick={() => void copyValue('subUrl', subscription.subscriptionURL)}
              >
                {copiedField === 'subUrl' ? (
                  <Check className='text-primary size-4' aria-hidden='true' />
                ) : (
                  <Copy className='size-4' aria-hidden='true' />
                )}
              </Button>
            </div>
          </div>
        </div>
      ) : null}

      {/* Dynamic Numbered Timeline Spine (LangSmith precedent: GUI desktop steps, CLI scoped strictly to Linux) */}
      {configuredSteps.length > 0 && (
        <ol className='relative max-w-3xl space-y-8 before:bg-border/80 before:absolute before:top-4 before:bottom-4 before:left-[13px] before:w-px'>
          {configuredSteps.map((step, idx) => {
            const requiresSub = isSubscriptionDependentCommand(step.code);
            // Strictly zero terminal code blocks on Windows / macOS / Android tabs (CLI only on Linux)
            const showStepCode = Boolean(step.code && isLinuxHeadless && (!requiresSub || hasLiveSubscription));
            const stepCopyCmd = showStepCode
              ? requiresSub
                ? interpolateSubscriptionCommand(step.code, subURL)
                : step.code
              : '';
            const stepDisplayCmd = showStepCode
              ? requiresSub
                ? interpolateSubscriptionCommand(step.code, displaySubURL)
                : step.code
              : '';
            const stepFieldKey = `step-cmd-${idx}`;

            return (
              <li key={`${idx}-${step.title}`} className='relative pl-10'>
                <span
                  aria-hidden='true'
                  className={cn(
                    'bg-background absolute top-0.5 left-0 flex size-7 items-center justify-center rounded-full border text-xs font-semibold tabular-nums',
                    idx === 0 ? 'border-primary text-primary' : 'border-border text-foreground'
                  )}
                >
                  {idx + 1}
                </span>

                <div className='space-y-3'>
                  <div className='space-y-1'>
                    <h2 className='text-foreground text-base leading-[1.35] font-semibold'>{step.title}</h2>
                    {step.description && (
                      <p className='text-muted-foreground max-w-[38ic] text-sm leading-relaxed'>{step.description}</p>
                    )}
                  </div>

                  {/* Step 1 OS selector: Windows/macOS show GUI downloads + tip only; Linux shows terminal commands */}
                  {idx === 0 && (
                    <div className='space-y-3 pt-0.5'>
                      <div className='flex flex-wrap items-center justify-between gap-2'>
                        <div
                          role='tablist'
                          aria-label={t('portal.selectPlatform')}
                          className='bg-secondary/80 inline-flex flex-wrap items-center gap-1 rounded-lg p-1'
                        >
                          {OS_TABS.map((tab) => {
                            const active = osTab === tab.id;
                            return (
                              <button
                                key={tab.id}
                                type='button'
                                role='tab'
                                aria-selected={active}
                                onClick={() => setOsTab(tab.id)}
                                className={cn(
                                  'min-h-9 rounded-md px-3 text-xs font-medium transition-colors sm:text-sm',
                                  active ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
                                )}
                              >
                                {t(tab.labelKey)}
                              </button>
                            );
                          })}
                        </div>

                        <div className='flex flex-wrap items-center gap-x-3 gap-y-1 text-xs'>
                          <span
                            data-testid='kiki-latest-version-badge'
                            className='bg-secondary text-secondary-foreground inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 font-mono text-[11px] font-medium'
                          >
                            <span className='bg-primary size-1.5 rounded-full' aria-hidden='true' />
                            <span>
                              {latestVersion
                                ? t('portal.kikiLatestSyncedBadge', { version: latestVersion })
                                : t('portal.kikiLatestAutoSyncFallback')}
                            </span>
                          </span>
                          <a
                            href={releasesURL}
                            target='_blank'
                            rel='noopener noreferrer'
                            data-testid='kiki-github-releases-link'
                            className='text-muted-foreground hover:text-primary inline-flex items-center gap-0.5 underline-offset-4 transition-colors hover:underline'
                          >
                            <span>{t('portal.viewGithubReleases')}</span>
                            <ArrowUpRight className='size-3.5' aria-hidden='true' />
                          </a>
                        </div>
                      </div>

                      {osTab === 'android' ? (
                        <div className='flex flex-wrap gap-2.5' data-testid='kiki-download-links'>
                          <button
                            type='button'
                            disabled
                            aria-disabled='true'
                            data-testid='android-download-disabled'
                            className='border-border/70 bg-secondary/55 text-muted-foreground inline-flex min-h-10 cursor-not-allowed items-center gap-2 rounded-lg border px-3.5 py-2 text-sm font-medium opacity-75'
                          >
                            <Download className='size-4 shrink-0' aria-hidden='true' />
                            <span>{t('portal.androidDownloadDisabledLabel')}</span>
                          </button>
                        </div>
                      ) : (
                        downloads.length > 0 && (
                          <div className='flex flex-wrap gap-2.5' data-testid='kiki-download-links'>
                            {downloads.map((dl, dlIdx) => (
                              <a
                                key={`${dl.platform}-${dlIdx}`}
                                href={dl.url}
                                target={/^https?:\/\//i.test(dl.url) ? '_blank' : undefined}
                                rel={/^https?:\/\//i.test(dl.url) ? 'noopener noreferrer' : undefined}
                                data-primary={dl.isPrimary ? 'true' : 'false'}
                                className={cn(
                                  'inline-flex min-h-10 items-center gap-2 rounded-lg border px-3.5 py-2 text-sm font-medium transition-colors',
                                  dl.isPrimary
                                    ? 'border-primary/45 bg-primary/10 text-foreground hover:bg-primary/15'
                                    : 'border-border/80 bg-background text-muted-foreground hover:bg-secondary/70 hover:text-foreground'
                                )}
                              >
                                <Download
                                  className={cn('size-4 shrink-0', dl.isPrimary ? 'text-primary' : 'text-muted-foreground')}
                                  aria-hidden='true'
                                />
                                <span>{dl.label}</span>
                                {dl.note && <span className='text-muted-foreground text-xs font-normal'>· {dl.note}</span>}
                              </a>
                            ))}
                          </div>
                        )
                      )}

                      <p className='text-muted-foreground max-w-[40ic] text-xs leading-relaxed'>{t(osTipKey[osTab])}</p>

                      {isLinuxHeadless && displayLinuxInstallCmd && (
                        <div className='space-y-2.5' data-testid='linux-cli-commands'>
                          <div className='overflow-hidden rounded-lg bg-[#211d1a] text-[#f5f0e8] dark:bg-[#191614]'>
                            <div className='flex items-center justify-between border-b border-white/10 px-3.5 py-2 text-xs text-[#c7beb2]'>
                              <span className='font-mono'>bash · install &amp; subscribe</span>
                              <button
                                type='button'
                                onClick={() => void copyValue('linuxInstall', linuxInstallCmd)}
                                className='inline-flex min-h-7 items-center gap-1.5 rounded px-2 text-xs text-[#ebe3d7] transition-colors hover:bg-white/10'
                              >
                                {copiedField === 'linuxInstall' ? (
                                  <Check className='size-3.5' aria-hidden='true' />
                                ) : (
                                  <Copy className='size-3.5' aria-hidden='true' />
                                )}
                                <span>{copiedField === 'linuxInstall' ? t('portal.copied') : t('portal.copyCode')}</span>
                              </button>
                            </div>
                            <pre className='px-3.5 py-3 font-mono text-xs leading-relaxed sm:text-[13px]'>
                              <code className='break-all whitespace-pre-wrap'>{displayLinuxInstallCmd}</code>
                            </pre>
                          </div>

                          {displayLinuxCliSubscribeCmd && (
                            <div className='bg-secondary/75 flex items-start justify-between gap-2 rounded-lg px-3.5 py-2.5'>
                              <pre className='text-foreground min-w-0 flex-1 font-mono text-xs leading-relaxed'>
                                <code className='break-all whitespace-pre-wrap'>{displayLinuxCliSubscribeCmd}</code>
                              </pre>
                              <Button
                                type='button'
                                variant='ghost'
                                size='icon'
                                className='size-8 shrink-0'
                                aria-label={t('portal.copyCliCommand')}
                                onClick={() => void copyValue('linuxCli', linuxCliSubscribeCmd)}
                              >
                                {copiedField === 'linuxCli' ? (
                                  <Check className='text-primary size-3.5' aria-hidden='true' />
                                ) : (
                                  <Copy className='size-3.5' aria-hidden='true' />
                                )}
                              </Button>
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  )}

                  {showStepCode && (
                    <div className='bg-secondary/70 flex items-start justify-between gap-2 rounded-lg px-3.5 py-2.5'>
                      <pre className='text-foreground min-w-0 flex-1 font-mono text-xs leading-relaxed'>
                        <code className='break-all whitespace-pre-wrap'>{stepDisplayCmd}</code>
                      </pre>
                      <Button
                        type='button'
                        variant='ghost'
                        size='icon'
                        className='size-8 shrink-0'
                        aria-label={t('portal.copyCode')}
                        onClick={() => void copyValue(stepFieldKey, stepCopyCmd)}
                      >
                        {copiedField === stepFieldKey ? (
                          <Check className='text-primary size-3.5' aria-hidden='true' />
                        ) : (
                          <Copy className='size-3.5' aria-hidden='true' />
                        )}
                      </Button>
                    </div>
                  )}
                </div>
              </li>
            );
          })}
        </ol>
      )}

      {/* Dynamic Collapsible WeChat Kiki Personal Assistant Guide + Skills Hint (hidden when elevated to Tips/Spotlight) */}
      {((!hideWechatInline && wechatSteps.length > 0) || (!hideSkillsHint && onboarding?.skillsHint)) && (
        <div className='max-w-3xl space-y-4'>
          {!hideWechatInline && wechatSteps.length > 0 && (
          <Collapsible open={wechatOpen} onOpenChange={setWechatOpen} className='border-border/70 border-y py-3'>
            <CollapsibleTrigger asChild>
              <button
                type='button'
                className='flex min-h-10 w-full items-center justify-between gap-2 text-left text-sm font-medium'
              >
                <span className='flex items-center gap-2'>
                  <MessageSquare className='text-primary size-4 shrink-0' aria-hidden='true' />
                  <span>{t('portal.wechatBindingTitle')}</span>
                </span>
                <ChevronDown
                  className={cn('text-muted-foreground size-4 shrink-0 transition-transform duration-200', wechatOpen && 'rotate-180')}
                  aria-hidden='true'
                />
              </button>
            </CollapsibleTrigger>
            <CollapsibleContent className='CollapsibleContent'>
              <ol className='border-border/50 mt-3 space-y-3 border-t pt-3'>
                {wechatSteps.map((step, idx) => (
                  <li key={idx} className='flex gap-3 text-sm'>
                    <span className='text-primary shrink-0 pt-0.5 font-mono text-xs font-semibold tabular-nums'>
                      {String(idx + 1).padStart(2, '0')}
                    </span>
                    <div className='min-w-0 space-y-1'>
                      <p className='text-foreground font-medium'>{step.title}</p>
                      <p className='text-muted-foreground max-w-[36ic] text-xs leading-relaxed sm:text-sm'>{step.description}</p>
                      {step.code && (
                        <pre className='bg-secondary/80 text-foreground mt-1.5 rounded px-2.5 py-1.5 font-mono text-xs'>
                          <code className='break-all whitespace-pre-wrap'>{step.code}</code>
                        </pre>
                      )}
                    </div>
                  </li>
                ))}
              </ol>
              {wechatGuide && (
                <div className='mt-3 pt-1'>
                  <Link
                    to='/portal/guides'
                    search={{ doc: wechatGuide.slug }}
                    className='text-primary inline-flex items-center gap-1 text-xs font-medium underline-offset-4 hover:underline'
                  >
                    <span>{t('portal.readFullGuide')}</span>
                    <ArrowUpRight className='size-3.5' aria-hidden='true' />
                  </Link>
                </div>
              )}
            </CollapsibleContent>
          </Collapsible>
        )}

          {!hideSkillsHint && onboarding?.skillsHint && (
            <div className='flex flex-wrap items-center justify-between gap-3 text-sm'>
              <p className='text-muted-foreground max-w-[36ic] text-xs leading-relaxed sm:text-sm'>{onboarding.skillsHint}</p>
              <Link
                to='/portal/skills'
                className='text-primary inline-flex min-h-9 shrink-0 items-center gap-1 text-sm font-medium underline-offset-4 hover:underline'
              >
                <span>{t('portal.browseSkills')}</span>
                <ArrowUpRight className='size-4' aria-hidden='true' />
              </Link>
            </div>
          )}
        </div>
      )}

      {/* Rotate Subscription Confirmation Dialog */}
      <Dialog open={rotateDialogOpen} onOpenChange={setRotateDialogOpen}>
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>{t('portal.rotateSubscriptionTitle')}</DialogTitle>
            <DialogDescription>{t('portal.rotateSubscriptionDesc')}</DialogDescription>
          </DialogHeader>
          <div className='flex items-start gap-2.5 py-2'>
            <Checkbox
              id='rotate-key-too'
              checked={rotateKeyToo}
              onCheckedChange={(checked) => setRotateKeyToo(checked === true)}
              className='mt-0.5'
            />
            <div className='space-y-1'>
              <Label htmlFor='rotate-key-too' className='flex items-center gap-1.5 text-sm font-medium'>
                <KeyRound className='size-3.5' aria-hidden='true' />
                {t('portal.rotateBoundKeyOption')}
              </Label>
              <p className='text-muted-foreground text-xs leading-relaxed'>{t('portal.rotateBoundKeyHint')}</p>
            </div>
          </div>
          <DialogFooter>
            <Button type='button' variant='outline' onClick={() => setRotateDialogOpen(false)}>
              {t('portal.cancel')}
            </Button>
            <Button
              type='button'
              variant='destructive'
              disabled={rotateMutation.isPending}
              onClick={() => rotateMutation.mutate()}
            >
              {rotateMutation.isPending ? t('common.buttons.processing') : t('portal.confirmRotateSubscription')}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  );
}
