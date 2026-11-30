import { useEffect, useRef, useState } from 'react';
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
  Info,
  KeyRound,
  Link2,
  MessageSquare,
  RefreshCw,
} from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { CodeBlock } from '@/components/ai-elements/code-block';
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
  type PortalKey,
  type PortalOnboardingSettings,
  type PortalOnboardingStep,
  type PortalSubscriptionView,
} from './data';
import {
  CODEX_TASTE_ARCHIVE_PATH,
  CODEX_TASTE_REPO_URL,
  DEFAULT_KIKI_RELEASES_URL,
  buildCodexConfigToml,
  buildCodexEnvCommand,
  buildCodexTasteCommand,
  buildKikiSubscribeSchemeURL,
  buildOSInstallCommand,
  cohortLabelKey,
  interpolateSubscriptionCommand,
  isSubscriptionDependentCommand,
  maskSubscriptionURL,
  resolveGatewayDataOrigin,
  resolveOSDownloads,
  resolvePortalWebOrigin,
  type CodexAuthMode,
  type CodexEnvOS,
  type CodexTasteInstallMode,
  type PortalOSTarget,
} from './portal-helpers';

type PortalClientTab = 'kiki' | 'codex';
type CodexModelChoice = 'gpt-6.2-sol' | 'gpt-6-luna';

interface OnboardingSpineProps {
  projectID: number;
  callable?: boolean;
  onboarding?: PortalOnboardingSettings;
  guides?: PortalDocument[];
  subscription?: PortalSubscriptionView;
  subscriptionLoading?: boolean;
  subscriptionError?: Error | null;
  keys?: PortalKey[];
  hideSkillsHint?: boolean;
  hideWechatInline?: boolean;
}

const OS_TABS: { id: PortalOSTarget; labelKey: string }[] = [
  { id: 'windows', labelKey: 'portal.osWindows' },
  { id: 'macos', labelKey: 'portal.osMacOS' },
  { id: 'linux', labelKey: 'portal.osLinux' },
  { id: 'android', labelKey: 'portal.osAndroid' },
];

const CODEX_INSTALL_CLI_CMD = 'npm install -g @openai/codex';

const KIKI_STARTER_PROMPTS = [
  {
    id: 'paper-compare',
    titleKey: 'portal.starterPrompts.paperCompareTitle',
    promptKey: 'portal.starterPrompts.paperComparePrompt',
  },
  {
    id: 'data-table',
    titleKey: 'portal.starterPrompts.dataTableTitle',
    promptKey: 'portal.starterPrompts.dataTablePrompt',
  },
  {
    id: 'code-debug',
    titleKey: 'portal.starterPrompts.codeDebugTitle',
    promptKey: 'portal.starterPrompts.codeDebugPrompt',
  },
] as const;

export function OnboardingSpine({
  projectID,
  callable = true,
  onboarding,
  guides = [],
  subscription,
  subscriptionLoading,
  subscriptionError,
  keys = [],
  hideSkillsHint = false,
  hideWechatInline = false,
}: OnboardingSpineProps) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [clientTab, setClientTab] = useState<PortalClientTab>('kiki');
  const [revealSubURL, setRevealSubURL] = useState(false);
  const [copiedField, setCopiedField] = useState<string | null>(null);
  const [osTab, setOsTab] = useState<PortalOSTarget>('windows');
  const [codexModel, setCodexModel] = useState<CodexModelChoice>('gpt-6.2-sol');
  const [codexAuthMode, setCodexAuthMode] = useState<CodexAuthMode>('bearer');
  const [codexEnvOS, setCodexEnvOS] = useState<CodexEnvOS>('windows');
  const [codexTasteMode, setCodexTasteMode] = useState<CodexTasteInstallMode>('windows');
  const [codexCliOpen, setCodexCliOpen] = useState(false);
  const [codexRevealing, setCodexRevealing] = useState(false);
  const [wechatOpen, setWechatOpen] = useState(false);
  const [rotateDialogOpen, setRotateDialogOpen] = useState(false);
  const [rotateKeyToo, setRotateKeyToo] = useState(false);

  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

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

  async function copyValue(field: string, value: string, successMessage?: string) {
    try {
      await navigator.clipboard.writeText(value);
      setCopiedField(field);
      toast.success(successMessage || t('portal.copied'));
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
  const specialEdition = latestRelease?.specialEdition === true;
  const editionLabel = latestRelease?.editionLabel || t('portal.kikiSpecialEditionLabel');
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
    windows: latestRelease?.specialTargets?.['windows-x64'] !== undefined ? 'portal.osTipWindowsSpecial' : 'portal.osTipWindows',
    macos: 'portal.osTipMacOS',
    linux: 'portal.osTipLinux',
    android: 'portal.osTipAndroid',
  };

  const cohortDisplay = subscription?.cohort
    ? cohortLabelKey(subscription.cohort)
      ? t(cohortLabelKey(subscription.cohort)!)
      : subscription.cohort
    : '';

  // Resolve personal key for Codex Desktop / CLI lazy reveal
  const enabledKeys = keys.filter((k) => k.status === 'enabled');
  const preferredCodexKey =
    (subscription?.keyID ? enabledKeys.find((k) => k.id === subscription.keyID) : undefined) || enabledKeys[0];
  const activeKeyID = preferredCodexKey?.id ?? (callable && subscription?.keyID ? subscription.keyID : null);
  const activeMaskedKey = preferredCodexKey?.maskedKey || subscription?.maskedKey || 'ah-••••••••';
  const gatewayOrigin = typeof window !== 'undefined' ? resolveGatewayDataOrigin(window.location.origin) : 'https://api.zjuam.art';
  const portalWebOrigin = typeof window !== 'undefined' ? resolvePortalWebOrigin(window.location.origin) : 'https://kiki.zjuam.art';

  const codexTomlPreview = buildCodexConfigToml(gatewayOrigin, codexModel, activeMaskedKey, codexAuthMode);
  const codexEnvPreview = buildCodexEnvCommand(codexEnvOS, activeMaskedKey);
  const codexTasteCmd = buildCodexTasteCommand(codexTasteMode, portalWebOrigin);

  async function copyCodexWithRealKey(kind: 'toml' | 'env') {
    if (!callable || !activeKeyID) {
      toast.error(t('portal.noKeysHelp'));
      return;
    }
    setCodexRevealing(true);
    try {
      const { revealKey } = await portalRequest<{ revealKey: string }>('mutation Reveal($id: Int!) { revealKey(id: $id) }', {
        id: activeKeyID,
      });
      if (!mounted.current) return;
      const text =
        kind === 'toml'
          ? buildCodexConfigToml(gatewayOrigin, codexModel, revealKey, 'bearer')
          : buildCodexEnvCommand(codexEnvOS, revealKey);
      const field = kind === 'toml' ? 'codexTomlKey' : 'codexEnvKey';
      await navigator.clipboard.writeText(text);
      setCopiedField(field);
      toast.success(t('portal.codexCopiedWithKey'));
      setTimeout(() => setCopiedField((prev) => (prev === field ? null : prev)), 2200);
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t('portal.copyFailed'));
    } finally {
      if (mounted.current) setCodexRevealing(false);
    }
  }

  const renderKikiSubscriptionCard = () => {
    if (subscriptionLoading) {
      return (
        <div className='max-w-3xl space-y-2.5'>
          <Skeleton className='h-10 w-52' />
          <Skeleton className='h-12 w-full' />
        </div>
      );
    }
    if (subscriptionError) {
      return (
        <div className='bg-secondary/70 text-muted-foreground max-w-3xl rounded-xl px-4 py-3 text-sm leading-relaxed'>
          {subscriptionError.message}
        </div>
      );
    }
    if (!callable) {
      return (
        <div className='bg-secondary/70 text-muted-foreground max-w-3xl rounded-xl px-4 py-3 text-sm leading-relaxed'>
          {t('portal.noModelsHelp')}
        </div>
      );
    }
    if (!subscription) return null;

    return (
      <div className='border-border/75 bg-card space-y-3.5 rounded-xl border p-4 sm:p-5'>
        <p data-testid='kiki-import-sequence-hint' className='text-muted-foreground text-xs leading-relaxed'>
          {t('portal.importSequenceHint')}
        </p>

        <div className='flex flex-wrap items-center justify-between gap-2.5'>
          <div className='flex flex-wrap items-center gap-2'>
            <Button asChild className='h-10 px-4 text-sm font-medium'>
              <a href={autoSchemeURL} data-testid='kiki-one-click-import'>
                <ExternalLink className='mr-1.5 size-4' aria-hidden='true' />
                {t('portal.oneClickImportKiki')}
              </a>
            </Button>
            <Button
              type='button'
              variant='outline'
              className='h-10 px-3.5 text-sm'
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
            <Button asChild variant='ghost' className='text-muted-foreground hover:text-foreground h-10 px-3 text-sm'>
              <a href={onceSchemeURL} data-testid='kiki-one-time-import'>
                {t('portal.oneTimeImportKiki')}
              </a>
            </Button>
          </div>
          {cohortDisplay && (
            <Link
              to='/portal/profile'
              title={t('portal.labGroupSwitchHint')}
              data-testid='subscription-lab-group-link'
              className='bg-secondary text-secondary-foreground hover:bg-secondary/80 inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-xs font-medium transition-colors'
            >
              <span>{cohortDisplay}</span>
              <span className='text-primary text-[11px]'>{t('portal.labGroupChangeAction')}</span>
            </Link>
          )}
        </div>

        <div className='space-y-1.5'>
          <div className='flex flex-wrap items-center justify-between gap-2 text-xs'>
            <span className='text-muted-foreground font-medium'>{t('portal.subscriptionLinkLabel')}</span>
            <div className='flex flex-wrap items-center gap-x-3 gap-y-1'>
              <span className='text-muted-foreground font-mono tabular-nums'>
                {t('portal.boundKeyLabel')}: {subscription.maskedKey}{' '}
                <Link to='/portal/keys' className='text-primary ml-1 underline-offset-4 hover:underline'>
                  {t('portal.manageKeys')}
                </Link>
              </span>
              <button
                type='button'
                onClick={() => setRotateDialogOpen(true)}
                className='text-muted-foreground hover:text-foreground inline-flex items-center gap-1 underline-offset-4 hover:underline'
              >
                <RefreshCw className='size-3' aria-hidden='true' />
                <span>{t('portal.rotateSubscription')}</span>
              </button>
            </div>
          </div>
          <div className='bg-secondary/75 flex items-center gap-1.5 rounded-lg px-3 py-1.5'>
            <code
              data-testid='subscription-url-value'
              className='text-foreground min-w-0 flex-1 font-mono text-xs break-all sm:text-[12.5px]'
            >
              {displaySubURL}
            </code>
            <Button
              type='button'
              variant='ghost'
              size='icon'
              className='size-8 shrink-0'
              aria-label={revealSubURL ? t('portal.hideUrl') : t('portal.revealUrl')}
              onClick={() => setRevealSubURL((v) => !v)}
            >
              {revealSubURL ? <EyeOff className='size-4' aria-hidden='true' /> : <Eye className='size-4' aria-hidden='true' />}
            </Button>
            <Button
              type='button'
              variant='ghost'
              size='icon'
              className='size-8 shrink-0'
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
    );
  };

  const embedsSubInStep2 = configuredSteps.length >= 2;

  return (
    <section aria-labelledby='portal-onboarding-heading' className='space-y-6'>
      <header className='max-w-[54ic] space-y-2'>
        <h1 id='portal-onboarding-heading' className='text-foreground text-2xl leading-[1.26] font-semibold tracking-normal sm:text-[28px]'>
          {onboarding?.heroTitle || t('portal.defaultHeroTitle')}
        </h1>
        {(onboarding?.heroSubtitle || t('portal.defaultHeroSubtitle')) && (
          <p className='text-muted-foreground text-sm leading-[1.68] sm:text-[15px]'>
            {onboarding?.heroSubtitle || t('portal.defaultHeroSubtitle')}
          </p>
        )}
      </header>

      {/* Plain-Language 3-Item Orientation Strip (hairline-divided, <=2 lines per row, zero card-wall clutter) */}
      <dl
        data-testid='portal-orientation-strip'
        className='border-border/75 divide-border/55 max-w-3xl divide-y border-y text-xs sm:text-[13px]'
      >
        <div className='grid gap-1 py-2.5 sm:grid-cols-[220px_minmax(0,1fr)] sm:items-baseline sm:gap-5'>
          <dt className='text-foreground font-semibold'>{t('portal.orientation.kikiTitle')}</dt>
          <dd className='text-muted-foreground leading-[1.6]'>{t('portal.orientation.kikiDesc')}</dd>
        </div>
        <div className='grid gap-1 py-2.5 sm:grid-cols-[220px_minmax(0,1fr)] sm:items-baseline sm:gap-5'>
          <dt className='text-foreground font-semibold'>{t('portal.orientation.codexTitle')}</dt>
          <dd className='text-muted-foreground leading-[1.6]'>
            <span>{t('portal.orientation.codexDesc')} </span>
            {clientTab !== 'codex' && (
              <button
                type='button'
                onClick={() => setClientTab('codex')}
                className='text-primary inline-flex items-center gap-0.5 font-medium underline-offset-4 hover:underline'
              >
                <span>{t('portal.orientation.switchToCodex')}</span>
              </button>
            )}
          </dd>
        </div>
        <div className='grid gap-1 py-2.5 sm:grid-cols-[220px_minmax(0,1fr)] sm:items-baseline sm:gap-5'>
          <dt className='text-foreground font-semibold'>{t('portal.orientation.limitTitle')}</dt>
          <dd className='text-muted-foreground leading-[1.6]'>
            <span>{t('portal.orientation.limitDesc')} </span>
            <Link
              to='/portal/guides'
              search={{ doc: 'translation-and-api' }}
              className='text-primary inline-flex items-center gap-0.5 font-medium underline-offset-4 hover:underline'
            >
              <span>{t('portal.orientation.translationGuideLink')}</span>
              <ArrowUpRight className='size-3.5' aria-hidden='true' />
            </Link>
          </dd>
        </div>
      </dl>

      {/* Primary Stage Client Switcher Tabs (Kiki Desktop vs OpenAI Codex Desktop / IDE) */}
      <div className='max-w-3xl space-y-6'>
        <div
          role='tablist'
          aria-label={t('portal.clientSwitcherLabel')}
          data-testid='client-switcher-tabs'
          className='border-border/70 bg-secondary/75 grid grid-cols-1 gap-1 rounded-xl border p-1 sm:inline-grid sm:grid-cols-2'
        >
          <button
            type='button'
            role='tab'
            aria-selected={clientTab === 'kiki'}
            data-testid='client-tab-kiki'
            onClick={() => setClientTab('kiki')}
            className={cn(
              'flex min-h-10 flex-wrap items-center justify-center gap-2 rounded-lg px-4 py-2 text-sm font-semibold transition-colors',
              clientTab === 'kiki'
                ? 'bg-background text-foreground shadow-2xs'
                : 'text-muted-foreground hover:text-foreground'
            )}
          >
            <span>{t('portal.clientTabKiki')}</span>
            <span
              className={cn(
                'rounded-full px-2 py-0.5 text-[11px] font-medium',
                clientTab === 'kiki' ? 'bg-primary/12 text-primary' : 'bg-background/70 text-muted-foreground'
              )}
            >
              {t('portal.clientTabKikiBadge')}
            </span>
          </button>

          <button
            type='button'
            role='tab'
            aria-selected={clientTab === 'codex'}
            data-testid='client-tab-codex'
            onClick={() => setClientTab('codex')}
            className={cn(
              'flex min-h-10 flex-wrap items-center justify-center gap-2 rounded-lg px-4 py-2 text-sm font-semibold transition-colors',
              clientTab === 'codex'
                ? 'bg-background text-foreground shadow-2xs'
                : 'text-muted-foreground hover:text-foreground'
            )}
          >
            <span>{t('portal.clientTabCodex')}</span>
            <span
              className={cn(
                'rounded-full px-2 py-0.5 text-[11px] font-medium',
                clientTab === 'codex' ? 'bg-primary/12 text-primary' : 'bg-background/70 text-muted-foreground'
              )}
            >
              {t('portal.clientTabCodexBadge')}
            </span>
          </button>
        </div>

        {clientTab === 'kiki' ? (
          <div className='space-y-6' data-testid='kiki-onboarding-spine'>
            {!embedsSubInStep2 && renderKikiSubscriptionCard()}

            {configuredSteps.length > 0 && (
              <ol className='relative space-y-7 before:bg-border/80 before:absolute before:top-4 before:bottom-4 before:left-[13px] before:w-px'>
                {configuredSteps.map((step, idx) => {
                  const requiresSub = isSubscriptionDependentCommand(step.code);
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
                          idx === 0 || idx === 1 ? 'border-primary text-primary' : 'border-border text-foreground'
                        )}
                      >
                        {idx + 1}
                      </span>

                      <div className='space-y-3'>
                        <div className='space-y-1'>
                          <h2 className='text-foreground text-base leading-[1.35] font-semibold'>{step.title}</h2>
                          {step.description && (
                            <p className='text-muted-foreground max-w-[46ic] text-sm leading-relaxed'>{step.description}</p>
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
                                        'min-h-8 rounded-md px-3 text-xs font-medium transition-colors sm:text-sm',
                                        active
                                          ? 'bg-background text-foreground shadow-2xs'
                                          : 'text-muted-foreground hover:text-foreground'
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
                                    {specialEdition
                                      ? latestVersion
                                        ? t('portal.kikiLatestSpecialBadge', { version: latestVersion, editionLabel })
                                        : editionLabel
                                      : latestVersion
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
                                <div className='space-y-2' data-testid='kiki-download-links'>
                                  {downloads.map((dl, dlIdx) => (
                                    <div key={`${dl.platform}-${dlIdx}`} className='flex flex-wrap items-center gap-x-2.5 gap-y-1.5'>
                                      <a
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
                                      {dl.fallbackUrl && (
                                        <a
                                          href={dl.fallbackUrl}
                                          target={/^https?:\/\//i.test(dl.fallbackUrl) ? '_blank' : undefined}
                                          rel={/^https?:\/\//i.test(dl.fallbackUrl) ? 'noopener noreferrer' : undefined}
                                          data-testid={
                                            dl.fallbackKind === 'official' ? 'git-official-download' : 'kiki-github-origin-download'
                                          }
                                          className='text-muted-foreground hover:text-primary inline-flex min-h-8 items-center gap-0.5 text-xs underline-offset-4 transition-colors hover:underline'
                                        >
                                          <span>
                                            {dl.fallbackKind === 'github-public'
                                              ? t('portal.githubPublicEditionDownload')
                                              : dl.fallbackKind === 'official'
                                                ? t('portal.gitOfficialDownload')
                                                : t('portal.githubOriginDownload')}
                                          </span>
                                          <ArrowUpRight className='size-3.5' aria-hidden='true' />
                                        </a>
                                      )}
                                    </div>
                                  ))}
                                </div>
                              )
                            )}

                            {(osTab === 'windows' || osTab === 'macos') && (
                              <p
                                data-testid='os-gatekeeper-tip'
                                className='border-border/65 bg-secondary/55 text-foreground/85 inline-flex max-w-full items-start gap-2 rounded-lg border px-3 py-1.5 text-xs leading-snug'
                              >
                                <Info className='text-primary mt-0.5 size-3.5 shrink-0' aria-hidden='true' />
                                <span>{t(osTab === 'windows' ? 'portal.osGatekeeperWindows' : 'portal.osGatekeeperMacOS')}</span>
                              </p>
                            )}

                            <p className='text-muted-foreground max-w-[46ic] text-xs leading-relaxed'>{t(osTipKey[osTab])}</p>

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

                        {/* Step 2: Live One-Click Subscription Card tucked directly into Step 2 */}
                        {idx === 1 && renderKikiSubscriptionCard()}

                        {/* Step 3: Compact copyable starter prompts + link to full Kiki guide */}
                        {idx === 2 && (
                          <div className='space-y-3 pt-0.5'>
                            <div
                              data-testid='kiki-starter-prompts'
                              className='border-border/75 bg-card overflow-hidden rounded-xl border'
                            >
                              <div className='border-border/60 bg-secondary/40 text-foreground border-b px-3.5 py-2 text-xs font-medium'>
                                {t('portal.starterPromptsTitle')}
                              </div>
                              <ul className='divide-border/55 divide-y'>
                                {KIKI_STARTER_PROMPTS.map((item) => {
                                  const promptText = t(item.promptKey);
                                  const fieldKey = `starter-${item.id}`;
                                  const isCopied = copiedField === fieldKey;
                                  return (
                                    <li key={item.id} className='flex items-start justify-between gap-3 px-3.5 py-2.5'>
                                      <div className='min-w-0 space-y-0.5'>
                                        <p className='text-foreground text-xs font-semibold'>{t(item.titleKey)}</p>
                                        <p className='text-muted-foreground text-xs leading-relaxed'>{promptText}</p>
                                      </div>
                                      <Button
                                        type='button'
                                        variant='outline'
                                        size='sm'
                                        data-testid={`copy-starter-${item.id}`}
                                        className='h-8 shrink-0 px-2.5 text-xs'
                                        onClick={() => void copyValue(fieldKey, promptText, t('portal.starterPromptCopied'))}
                                      >
                                        {isCopied ? (
                                          <Check className='text-primary mr-1 size-3.5' aria-hidden='true' />
                                        ) : (
                                          <Copy className='mr-1 size-3.5' aria-hidden='true' />
                                        )}
                                        <span>{isCopied ? t('portal.copied') : t('portal.starterPromptCopy')}</span>
                                      </Button>
                                    </li>
                                  );
                                })}
                              </ul>
                            </div>

                            <div className='flex flex-wrap items-center gap-x-4 gap-y-1 text-xs'>
                              <Link
                                to='/portal/guides'
                                search={{ doc: 'kiki-quickstart' }}
                                className='text-primary inline-flex items-center gap-1 font-medium underline-offset-4 hover:underline'
                              >
                                <span>{t('portal.readKikiFullGuide')}</span>
                                <ArrowUpRight className='size-3.5' aria-hidden='true' />
                              </Link>
                              <span className='text-muted-foreground'>{t('portal.kikiPrereqTroubleshootingHint')}</span>
                            </div>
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
          </div>
        ) : (
          /* Tab 2: OpenAI Codex Desktop / IDE Extension First-Class 3-Step Spine */
          <ol
            data-testid='codex-onboarding-spine'
            className='relative space-y-7 before:bg-border/80 before:absolute before:top-4 before:bottom-4 before:left-[13px] before:w-px'
          >
            {/* Codex Step 1: Open Codex Desktop / IDE Extension -> Settings -> Open config.toml */}
            <li className='relative pl-10'>
              <span
                aria-hidden='true'
                className='border-primary bg-background text-primary absolute top-0.5 left-0 flex size-7 items-center justify-center rounded-full border text-xs font-semibold tabular-nums'
              >
                1
              </span>
              <div className='space-y-2.5'>
                <div className='space-y-1'>
                  <h2 className='text-foreground text-base leading-[1.35] font-semibold'>{t('portal.codex.step1Title')}</h2>
                  <p className='text-muted-foreground max-w-[48ic] text-sm leading-relaxed'>{t('portal.codex.step1Desc')}</p>
                </div>

                <div className='border-border/70 bg-secondary/55 flex flex-wrap items-center gap-x-4 gap-y-1.5 rounded-lg border px-3.5 py-2.5 text-xs'>
                  <span>
                    <strong className='text-foreground font-medium'>Windows:</strong>{' '}
                    <code className='font-mono'>%USERPROFILE%\.codex\config.toml</code>
                  </span>
                  <span>
                    <strong className='text-foreground font-medium'>macOS / Linux:</strong>{' '}
                    <code className='font-mono'>~/.codex/config.toml</code>
                  </span>
                  <span className='text-muted-foreground'>{t('portal.codex.globalConfigWarn')}</span>
                </div>

                <Collapsible open={codexCliOpen} onOpenChange={setCodexCliOpen}>
                  <CollapsibleTrigger asChild>
                    <button
                      type='button'
                      data-testid='codex-cli-collapsible-trigger'
                      className='text-muted-foreground hover:text-foreground inline-flex min-h-7 items-center gap-1 text-xs font-medium transition-colors'
                    >
                      <span>{t('portal.codex.cliToggleLabel')}</span>
                      <ChevronDown
                        className={cn('size-3.5 transition-transform duration-200', codexCliOpen && 'rotate-180')}
                        aria-hidden='true'
                      />
                    </button>
                  </CollapsibleTrigger>
                  <CollapsibleContent className='CollapsibleContent pt-2'>
                    <div className='bg-secondary/75 flex items-center justify-between gap-2 rounded-lg px-3.5 py-2'>
                      <code className='text-foreground font-mono text-xs'>{CODEX_INSTALL_CLI_CMD}</code>
                      <Button
                        type='button'
                        variant='ghost'
                        size='sm'
                        className='h-8 px-2.5 text-xs'
                        data-testid='codex-copy-cli-install'
                        onClick={() => void copyValue('codexCliInstall', CODEX_INSTALL_CLI_CMD)}
                      >
                        {copiedField === 'codexCliInstall' ? (
                          <Check className='text-primary mr-1 size-3.5' aria-hidden='true' />
                        ) : (
                          <Copy className='mr-1 size-3.5' aria-hidden='true' />
                        )}
                        <span>{copiedField === 'codexCliInstall' ? t('portal.copied') : t('portal.copyCode')}</span>
                      </Button>
                    </div>
                  </CollapsibleContent>
                </Collapsible>
              </div>
            </li>

            {/* Codex Step 2: Copy Complete Desktop config.toml (auto-injects personal key via lazy revealKey) */}
            <li className='relative pl-10'>
              <span
                aria-hidden='true'
                className='border-primary bg-background text-primary absolute top-0.5 left-0 flex size-7 items-center justify-center rounded-full border text-xs font-semibold tabular-nums'
              >
                2
              </span>
              <div className='space-y-3'>
                <div className='space-y-1'>
                  <h2 className='text-foreground text-base leading-[1.35] font-semibold'>{t('portal.codex.step2Title')}</h2>
                  <p className='text-muted-foreground max-w-[48ic] text-sm leading-relaxed'>{t('portal.codex.step2Desc')}</p>
                </div>

                {/* Model + Auth Mode Switchers */}
                <div className='flex flex-wrap items-center justify-between gap-2'>
                  <div
                    role='tablist'
                    aria-label={t('portal.model')}
                    data-testid='codex-model-toggle'
                    className='bg-secondary/80 inline-flex flex-wrap items-center gap-1 rounded-lg p-1'
                  >
                    {(
                      [
                        { id: 'gpt-6.2-sol', labelKey: 'portal.codex.modelSol' },
                        { id: 'gpt-6-luna', labelKey: 'portal.codex.modelLuna' },
                      ] as const
                    ).map((m) => {
                      const active = codexModel === m.id;
                      return (
                        <button
                          key={m.id}
                          type='button'
                          role='tab'
                          aria-selected={active}
                          onClick={() => setCodexModel(m.id)}
                          className={cn(
                            'min-h-8 rounded-md px-2.5 text-xs font-medium transition-colors',
                            active ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
                          )}
                        >
                          {t(m.labelKey)}
                        </button>
                      );
                    })}
                  </div>

                  <div
                    role='tablist'
                    aria-label={t('portal.codex.authModeLabel')}
                    data-testid='codex-auth-mode-toggle'
                    className='bg-secondary/80 inline-flex flex-wrap items-center gap-1 rounded-lg p-1'
                  >
                    {(
                      [
                        { id: 'bearer', labelKey: 'portal.codex.authModeBearer' },
                        { id: 'env', labelKey: 'portal.codex.authModeEnv' },
                      ] as const
                    ).map((mode) => {
                      const active = codexAuthMode === mode.id;
                      return (
                        <button
                          key={mode.id}
                          type='button'
                          role='tab'
                          aria-selected={active}
                          data-testid={`codex-auth-mode-${mode.id}`}
                          onClick={() => setCodexAuthMode(mode.id)}
                          className={cn(
                            'min-h-8 rounded-md px-2.5 text-xs font-medium transition-colors',
                            active ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
                          )}
                        >
                          {t(mode.labelKey)}
                        </button>
                      );
                    })}
                  </div>
                </div>

                {/* Primary One-Click Copy Action + Bound Key Status */}
                <div className='flex flex-wrap items-center justify-between gap-2.5'>
                  {codexAuthMode === 'bearer' ? (
                    <Button
                      type='button'
                      className='h-10 px-4 text-sm font-medium'
                      data-testid='codex-copy-toml-with-key'
                      disabled={!callable || !activeKeyID || codexRevealing}
                      onClick={() => void copyCodexWithRealKey('toml')}
                    >
                      {copiedField === 'codexTomlKey' ? (
                        <Check className='mr-1.5 size-4' aria-hidden='true' />
                      ) : (
                        <Copy className='mr-1.5 size-4' aria-hidden='true' />
                      )}
                      <span>
                        {copiedField === 'codexTomlKey' ? t('portal.copied') : t('portal.codex.copyTomlWithKeyBtn')}
                      </span>
                    </Button>
                  ) : (
                    <Button
                      type='button'
                      variant='outline'
                      className='h-10 px-4 text-sm font-medium'
                      data-testid='codex-copy-toml-env'
                      onClick={() => void copyValue('codexTomlEnv', codexTomlPreview)}
                    >
                      {copiedField === 'codexTomlEnv' ? (
                        <Check className='mr-1.5 size-4' aria-hidden='true' />
                      ) : (
                        <Copy className='mr-1.5 size-4' aria-hidden='true' />
                      )}
                      <span>{copiedField === 'codexTomlEnv' ? t('portal.copied') : t('portal.codex.copyTomlEnvBtn')}</span>
                    </Button>
                  )}

                  <span className='text-muted-foreground font-mono text-xs tabular-nums'>
                    {activeKeyID ? (
                      <>
                        {t('portal.boundKeyLabel')}: {activeMaskedKey}{' '}
                        <Link to='/portal/keys' className='text-primary ml-1 underline-offset-4 hover:underline'>
                          {t('portal.manageKeys')}
                        </Link>
                      </>
                    ) : (
                      <Link to='/portal/keys' className='text-primary font-sans font-medium underline-offset-4 hover:underline'>
                        {t('portal.createKey')}
                      </Link>
                    )}
                  </span>
                </div>

                <div data-testid='codex-toml-preview'>
                  <CodeBlock
                    key={`${codexModel}:${codexAuthMode}:${activeMaskedKey}`}
                    code={codexTomlPreview}
                    language='toml'
                    className='max-w-full overflow-x-auto'
                  />
                </div>

                {/* Secondary OS Env Helper (shown when user selects env_key mode) */}
                {codexAuthMode === 'env' && (
                  <div
                    data-testid='codex-env-helper'
                    className='border-border/75 bg-card space-y-2.5 rounded-xl border p-3.5 sm:p-4'
                  >
                    <div className='flex flex-wrap items-center justify-between gap-2'>
                      <div
                        role='tablist'
                        aria-label={t('portal.selectPlatform')}
                        data-testid='codex-env-os-toggle'
                        className='bg-secondary/80 inline-flex items-center gap-1 rounded-lg p-1'
                      >
                        {(
                          [
                            { id: 'windows', labelKey: 'portal.codex.envOsWindows' },
                            { id: 'unix', labelKey: 'portal.codex.envOsUnix' },
                          ] as const
                        ).map((os) => {
                          const active = codexEnvOS === os.id;
                          return (
                            <button
                              key={os.id}
                              type='button'
                              role='tab'
                              aria-selected={active}
                              onClick={() => setCodexEnvOS(os.id)}
                              className={cn(
                                'min-h-8 rounded-md px-2.5 text-xs font-medium transition-colors',
                                active ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
                              )}
                            >
                              {t(os.labelKey)}
                            </button>
                          );
                        })}
                      </div>

                      <Button
                        type='button'
                        size='sm'
                        className='h-9 px-3.5 text-xs font-medium'
                        data-testid='codex-copy-env-with-key'
                        disabled={!callable || !activeKeyID || codexRevealing}
                        onClick={() => void copyCodexWithRealKey('env')}
                      >
                        {copiedField === 'codexEnvKey' ? (
                          <Check className='mr-1.5 size-3.5' aria-hidden='true' />
                        ) : (
                          <Copy className='mr-1.5 size-3.5' aria-hidden='true' />
                        )}
                        <span>
                          {copiedField === 'codexEnvKey' ? t('portal.copied') : t('portal.codex.copyEnvWithKeyBtn')}
                        </span>
                      </Button>
                    </div>
                    <pre className='bg-secondary/75 text-foreground overflow-x-auto rounded-lg px-3 py-2.5 font-mono text-xs leading-relaxed'>
                      <code className='break-all whitespace-pre-wrap'>{codexEnvPreview}</code>
                    </pre>
                  </div>
                )}

                <p className='text-muted-foreground max-w-[48ic] text-xs leading-relaxed'>{t('portal.codex.step2Note')}</p>
              </div>
            </li>

            {/* Codex Step 3: Optional Recommended NB-Corp/gpt-with-taste Behavioral Prompt Recipe */}
            <li className='relative pl-10'>
              <span
                aria-hidden='true'
                className='border-border bg-background text-foreground absolute top-0.5 left-0 flex size-7 items-center justify-center rounded-full border text-xs font-semibold tabular-nums'
              >
                3
              </span>
              <div className='space-y-2.5'>
                <div className='space-y-1'>
                  <h2 className='text-foreground text-base leading-[1.35] font-semibold'>{t('portal.codex.step3Title')}</h2>
                  <p className='text-muted-foreground max-w-[48ic] text-sm leading-relaxed'>{t('portal.codex.step3Desc')}</p>
                </div>

                <div
                  role='tablist'
                  aria-label={t('portal.codex.tasteModeLabel')}
                  data-testid='codex-taste-mode-toggle'
                  className='bg-secondary/80 inline-flex flex-wrap items-center gap-1 rounded-lg p-1'
                >
                  {(
                    [
                      { id: 'windows', labelKey: 'portal.codex.tasteModeWindows' },
                      { id: 'unix', labelKey: 'portal.codex.tasteModeUnix' },
                      { id: 'git', labelKey: 'portal.codex.tasteModeGit' },
                    ] as const
                  ).map((item) => {
                    const active = codexTasteMode === item.id;
                    return (
                      <button
                        key={item.id}
                        type='button'
                        role='tab'
                        aria-selected={active}
                        data-testid={`codex-taste-mode-${item.id}`}
                        onClick={() => setCodexTasteMode(item.id)}
                        className={cn(
                          'min-h-8 rounded-md px-2.5 text-xs font-medium transition-colors',
                          active ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
                        )}
                      >
                        {t(item.labelKey)}
                      </button>
                    );
                  })}
                </div>

                <div className='bg-secondary/75 flex items-center justify-between gap-2 rounded-lg px-3.5 py-2.5'>
                  <code
                    data-testid='codex-taste-command-text'
                    className='text-foreground min-w-0 flex-1 font-mono text-xs break-all'
                  >
                    {codexTasteCmd}
                  </code>
                  <Button
                    type='button'
                    variant='outline'
                    size='sm'
                    className='h-8 shrink-0 px-3 text-xs font-medium'
                    data-testid='codex-copy-taste'
                    onClick={() => void copyValue('codexTaste', codexTasteCmd)}
                  >
                    {copiedField === 'codexTaste' ? (
                      <Check className='text-primary mr-1.5 size-3.5' aria-hidden='true' />
                    ) : (
                      <Copy className='mr-1.5 size-3.5' aria-hidden='true' />
                    )}
                    <span>{copiedField === 'codexTaste' ? t('portal.copied') : t('portal.copyCode')}</span>
                  </Button>
                </div>

                <div className='flex flex-wrap items-center gap-x-4 gap-y-1.5 pt-0.5 text-xs'>
                  <Link
                    to='/portal/guides'
                    search={{ doc: 'codex-quickstart' }}
                    className='text-primary inline-flex items-center gap-1 font-medium underline-offset-4 hover:underline'
                  >
                    <span>{t('portal.codex.readFullGuide')}</span>
                    <ArrowUpRight className='size-3.5' aria-hidden='true' />
                  </Link>
                  <a
                    href={CODEX_TASTE_ARCHIVE_PATH}
                    data-testid='codex-taste-tgz-link'
                    className='text-muted-foreground hover:text-primary inline-flex items-center gap-1 underline-offset-4 hover:underline'
                  >
                    <Download className='size-3.5' aria-hidden='true' />
                    <span>{t('portal.codex.downloadTasteArchive')}</span>
                  </a>
                  <a
                    href={CODEX_TASTE_REPO_URL}
                    target='_blank'
                    rel='noopener noreferrer'
                    className='text-muted-foreground hover:text-primary inline-flex items-center gap-1 underline-offset-4 hover:underline'
                  >
                    <span>{t('portal.codex.openTasteRepo')}</span>
                    <ArrowUpRight className='size-3.5' aria-hidden='true' />
                  </a>
                </div>
              </div>
            </li>
          </ol>
        )}
      </div>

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
