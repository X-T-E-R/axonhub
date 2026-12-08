import { useEffect, useMemo, useState, type ComponentType } from 'react';
import { Link } from '@tanstack/react-router';
import * as Icons from '@lobehub/icons';
import { ArrowUpRight, ChevronDown, RotateCcw, Search, ShieldAlert } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { cn } from '@/lib/utils';
import { useSharedMinuteNow } from '@/lib/quota-clock';
import {
  KEYS_QUERY,
  MODEL_CHANNELS_QUERY,
  MODELS_QUERY,
  PERSONAL_MODEL_QUOTAS_QUERY,
  POOL_QUOTAS_QUERY,
  type PortalKey,
  type PortalModel,
  type PortalModelChannel,
  type PortalPersonalModelQuota,
  type PortalSeriesQuota,
  usePortalCurrency,
  usePortalQuery,
} from './data';
import { PortalEmpty, PortalError, usePortalGroup } from './layout';
import { PersonalModelQuotaList, PoolQuotaLedger } from './pool-quota-ledger';
import {
  annotatePortalSeries,
  classifySeriesFamily,
  deriveModelAccessPolicy,
  matchPersonalQuotasForModel,
  modelSupportsSurface,
  resolveSeriesRawApiFormats,
  type ModelAccessFilter,
  type ModelGroupMode,
} from './portal-helpers';
import { QuickStart } from './quick-start';
import { PortalTable } from './table';

function ModelIcon({ name }: { name: string }) {
  const Icon = Object.prototype.hasOwnProperty.call(Icons, name)
    ? (Icons[name as keyof typeof Icons] as ComponentType<{ className?: string }>)
    : null;
  return Icon ? <Icon className='text-muted-foreground size-4 shrink-0' /> : null;
}

const AVAILABILITY_FILTERS = ['all', 'abundant', 'healthy', 'limited'] as const;
const GROUP_MODES: { id: ModelGroupMode; labelKey: string }[] = [
  { id: 'family', labelKey: 'portal.groupByFamily' },
  { id: 'flat', labelKey: 'portal.groupByFlat' },
];
const ACCESS_FILTERS: { id: ModelAccessFilter; labelKey: string }[] = [
  { id: 'all', labelKey: 'portal.accessFilterAll' },
  { id: 'kiki', labelKey: 'portal.accessFilterKiki' },
  { id: 'codex', labelKey: 'portal.accessFilterCodex' },
  { id: 'other_harness', labelKey: 'portal.accessFilterOtherHarness' },
  { id: 'api', labelKey: 'portal.accessFilterApi' },
  { id: 'special', labelKey: 'portal.accessFilterSpecial' },
];

export default function PortalModels() {
  const { t } = useTranslation();
  const group = usePortalGroup();
  const [search, setSearch] = useState('');
  const [debounced, setDebounced] = useState('');
  const [statusFilter, setStatusFilter] = useState<(typeof AVAILABILITY_FILTERS)[number]>('all');
  const [accessFilter, setAccessFilter] = useState<ModelAccessFilter>('all');
  const [groupMode, setGroupMode] = useState<ModelGroupMode>('family');
  const [showRawModels, setShowRawModels] = useState(false);
  const [example, setExample] = useState<{ model: PortalModel; channelID: string } | null>(null);

  useEffect(() => {
    const timer = setTimeout(() => setDebounced(search), 200);
    return () => clearTimeout(timer);
  }, [search]);

  const poolQuotas = usePortalQuery<{ poolQuotas: PortalSeriesQuota[] }>(
    'pool-quotas',
    POOL_QUOTAS_QUERY,
    { projectID: group?.id },
    !!group?.member
  );

  const personalModelQuotas = usePortalQuery<{ personalModelQuotas: PortalPersonalModelQuota[] }>(
    'personal-model-quotas',
    PERSONAL_MODEL_QUOTAS_QUERY,
    { projectID: group?.id },
    !!group?.member
  );

  const currencyCode = usePortalCurrency();
  const nowMs = useSharedMinuteNow(showRawModels);
  const personalQuotasList = personalModelQuotas.data?.personalModelQuotas ?? [];
  const hasMultipleQuotaKeys = useMemo(
    () => new Set(personalQuotasList.map((q) => q.keyID)).size > 1,
    [personalQuotasList]
  );

  // Fetch real live AxonHub model metadata (`apiFormats`, `type`, `developer`, `contextLength`)
  const liveModels = usePortalQuery<{ models: PortalModel[] }>(
    'models-live-meta',
    MODELS_QUERY,
    { projectID: group?.id },
    !!group?.member
  );

  const rawChannels = usePortalQuery<{ modelChannels: PortalModelChannel[] }>(
    'model-channels',
    MODEL_CHANNELS_QUERY,
    { projectID: group?.id, search: debounced, type: '' },
    !!group?.member && showRawModels
  );

  const keys = usePortalQuery<{ keys: { items: PortalKey[] } }>(
    'keys',
    KEYS_QUERY,
    { projectID: group?.id, first: 100 },
    !!group?.member
  );

  const modelMap = useMemo(() => {
    const map = new Map<string, PortalModel>();
    for (const m of liveModels.data?.models ?? []) {
      map.set(m.id, m);
    }
    return map;
  }, [liveModels.data?.models]);

  const allSeries = useMemo(() => {
    const base = annotatePortalSeries(poolQuotas.data?.poolQuotas ?? [], {
      swe21LimitedFree: t('portal.swe21LimitedFree'),
    });
    const covered = new Set<string>();
    for (const s of base) {
      for (const mid of s.models) covered.add(mid.toLowerCase());
    }
    const extraSpecial: PortalSeriesQuota[] = [];
    for (const m of liveModels.data?.models ?? []) {
      const idLower = m.id.toLowerCase();
      if (covered.has(idLower)) continue;
      const isGenerativeOrMedia =
        /^(?:cloud-media|gpt-image|imagen|flux|seedance|tripo|tts|speech)/.test(idLower) ||
        ['image_generation', 'video_generation', 'embedding', 'rerank', 'audio', 'tts'].includes(
          (m.type || '').toLowerCase()
        );
      if (!isGenerativeOrMedia) continue;
      extraSpecial.push({
        slug: `live-${idLower.replace(/[^a-z0-9]+/g, '-')}`,
        title: idLower === 'cloud-media' ? t('portal.cloudMediaSeriesTitle') : m.name || m.id,
        subtitle: idLower === 'cloud-media' ? t('portal.cloudMediaSeriesSubtitle') : m.developer || '',
        badge: t('portal.autoDiscoveredBadge'),
        models: [m.id],
        apiFormats: m.apiFormats ?? [],
        whenToUse: idLower === 'cloud-media' ? t('portal.cloudMediaSeriesWhenToUse') : '',
        expectedQuota: '',
        availability: 'healthy',
        autoDiscovered: true,
        windows: [],
        nextResetAt: null,
        updatedAt: null,
      });
    }
    return [...base, ...extraSpecial];
  }, [poolQuotas.data?.poolQuotas, liveModels.data?.models, t]);

  const filteredSeries = useMemo(() => {
    const q = debounced.trim().toLowerCase();
    return allSeries.filter((item) => {
      if (statusFilter !== 'all' && item.availability !== statusFilter) return false;
      if (accessFilter !== 'all') {
        if (accessFilter === 'special') {
          if (classifySeriesFamily(item, modelMap) !== 'special') return false;
        } else {
          const rawFormats = resolveSeriesRawApiFormats(item, modelMap);
          const firstType = item.models.map((mid) => modelMap.get(mid)?.type).find(Boolean);
          const policy = deriveModelAccessPolicy([item.slug, ...item.models], rawFormats, firstType);
          if (!modelSupportsSurface(policy, accessFilter)) return false;
        }
      }
      if (!q) return true;
      const haystack = `${item.title} ${item.subtitle} ${item.badge} ${item.whenToUse} ${item.expectedQuota} ${item.models.join(' ')}`.toLowerCase();
      return haystack.includes(q);
    });
  }, [allSeries, modelMap, debounced, statusFilter, accessFilter]);

  const hasActiveFilters = statusFilter !== 'all' || accessFilter !== 'all' || search.trim() !== '';

  if (!group) return <PortalEmpty title={t('portal.noGroups')} description={t('portal.noGroupsHelp')} />;
  if (!group.member) return <PortalEmpty title={t('portal.noModels')} description={t('portal.noModelsHelp')} />;

  return (
    <div className='space-y-8'>
      <header className='space-y-2'>
        <h1 className='text-foreground text-2xl leading-[1.26] font-semibold tracking-normal sm:text-[28px]'>
          {t('portal.modelSeriesHeading')}
        </h1>
        <p className='text-muted-foreground max-w-[38ic] text-sm leading-[1.7]'>{t('portal.modelSeriesSubtitle')}</p>
      </header>

      {/* Concise External Harness & Anti-Ban Safety Line */}
      <div
        data-testid='models-safety-redline'
        className='border-border/75 bg-secondary/55 flex flex-col gap-2 rounded-xl border px-4 py-3 text-xs sm:flex-row sm:items-center sm:justify-between sm:gap-4'
      >
        <div className='flex items-start gap-2.5'>
          <ShieldAlert className='text-primary mt-0.5 size-4 shrink-0' aria-hidden='true' />
          <p className='text-muted-foreground max-w-[52ic] leading-relaxed'>{t('portal.safetyRedlineShort')}</p>
        </div>
        <Link
          to='/portal/guides'
          search={{ doc: 'why-kiki-and-rules' }}
          className='text-primary inline-flex shrink-0 items-center gap-1 font-medium underline-offset-4 hover:underline'
        >
          <span>{t('portal.viewExternalSafetyGuide')}</span>
          <ArrowUpRight className='size-3.5' aria-hidden='true' />
        </Link>
      </div>

      {/* Objective Filter & Family Grouping Toolbar */}
      <div className='space-y-3'>
        <div className='flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between'>
          <div className='flex flex-wrap items-center gap-3'>
            <div
              role='tablist'
              aria-label={t('portal.groupByLabel')}
              data-testid='model-group-toggle'
              className='bg-secondary/80 inline-flex items-center gap-1 rounded-lg p-1'
            >
              {GROUP_MODES.map((m) => {
                const active = groupMode === m.id;
                return (
                  <button
                    key={m.id}
                    type='button'
                    role='tab'
                    aria-selected={active}
                    onClick={() => setGroupMode(m.id)}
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

            <span className='bg-border hidden h-5 w-px sm:inline-block' aria-hidden='true' />

            <div role='tablist' aria-label={t('portal.status')} className='flex flex-wrap items-center gap-1.5'>
              {AVAILABILITY_FILTERS.map((key) => {
                const active = statusFilter === key;
                return (
                  <button
                    key={key}
                    type='button'
                    role='tab'
                    aria-selected={active}
                    onClick={() => setStatusFilter(key)}
                    className={cn(
                      'min-h-9 rounded-full px-3 text-xs font-medium transition-colors',
                      active
                        ? 'bg-primary text-primary-foreground'
                        : 'bg-secondary/75 text-muted-foreground hover:text-foreground'
                    )}
                  >
                    {key === 'all' ? t('common.all') : t(`portal.availability.${key}`)}
                  </button>
                );
              })}
            </div>
          </div>

          <div className='relative w-full lg:w-64'>
            <Search className='text-muted-foreground pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2' aria-hidden='true' />
            <Input
              aria-label={t('portal.search')}
              placeholder={t('portal.search')}
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className='bg-background h-10 pl-9 text-sm'
            />
          </div>
        </div>

        {/* Objective External-Access & Special Filter Row + Match Counter */}
        <div className='flex flex-wrap items-center justify-between gap-2.5'>
          <div
            role='tablist'
            aria-label={t('portal.accessBoundaryLabel')}
            data-testid='model-access-filters'
            className='flex flex-wrap items-center gap-1.5'
          >
            {ACCESS_FILTERS.map((flt) => {
              const active = accessFilter === flt.id;
              return (
                <button
                  key={flt.id}
                  type='button'
                  role='tab'
                  aria-selected={active}
                  data-testid={`access-filter-${flt.id}`}
                  onClick={() => setAccessFilter(flt.id)}
                  className={cn(
                    'min-h-8 rounded-full border px-3 text-xs font-medium transition-colors',
                    active
                      ? 'border-foreground bg-foreground text-background'
                      : 'border-border/80 bg-background text-muted-foreground hover:text-foreground'
                  )}
                >
                  {t(flt.labelKey)}
                </button>
              );
            })}
          </div>

          <div className='text-muted-foreground flex items-center gap-2.5 text-xs tabular-nums'>
            <span>{t('portal.modelsMatchSummary', { shown: filteredSeries.length, total: allSeries.length })}</span>
            {hasActiveFilters && (
              <button
                type='button'
                onClick={() => {
                  setStatusFilter('all');
                  setAccessFilter('all');
                  setSearch('');
                }}
                className='text-primary inline-flex min-h-7 items-center gap-1 font-medium underline-offset-4 hover:underline'
              >
                <RotateCcw className='size-3' aria-hidden='true' />
                <span>{t('portal.resetFilters')}</span>
              </button>
            )}
          </div>
        </div>
      </div>

      {/* Primary Protagonist: Family-Grouped Dynamic Model & Special Generative Ledger (100% live apiFormats) */}
      {poolQuotas.error ? (
        <PortalError error={poolQuotas.error} retry={() => void poolQuotas.refetch()} />
      ) : poolQuotas.isLoading ? (
        <div className='space-y-3'>
          {[0, 1, 2, 3, 4].map((i) => (
            <Skeleton key={i} className='h-20 w-full' />
          ))}
        </div>
      ) : (
        <PoolQuotaLedger
          series={filteredSeries}
          modelMap={modelMap}
          personalQuotas={personalQuotasList}
          currencyCode={currencyCode}
          groupMode={groupMode}
          showSpecChips
        />
      )}

      {/* External Harness & API Setup (QuickStart on Models page) */}
      <QuickStart keys={keys.data?.keys.items || []} />

      {/* Secondary Collapsible: Raw Authorized Model IDs & Direct API Snippets */}
      <Collapsible open={showRawModels} onOpenChange={setShowRawModels} className='border-border/70 border-t pt-5'>
        <CollapsibleTrigger asChild>
          <button
            type='button'
            className='text-muted-foreground hover:text-foreground flex min-h-10 w-full items-center justify-between text-left text-sm font-medium transition-colors'
          >
            <span>{t('portal.rawAuthorizedModelsToggle')}</span>
            <ChevronDown
              className={cn('size-4 shrink-0 transition-transform duration-200', showRawModels && 'rotate-180')}
              aria-hidden='true'
            />
          </button>
        </CollapsibleTrigger>
        <CollapsibleContent className='CollapsibleContent space-y-5 pt-4'>
          {rawChannels.error ? (
            <PortalError error={rawChannels.error} retry={() => void rawChannels.refetch()} />
          ) : rawChannels.isLoading ? (
            <Skeleton className='h-48 w-full' />
          ) : rawChannels.data?.modelChannels.length ? (
            rawChannels.data.modelChannels.map((channel) => (
              <section key={channel.id} className='space-y-3'>
                <h2 className='text-foreground flex items-center gap-2 text-sm font-semibold'>
                  <span>{channel.name}</span>
                  <Badge variant='secondary'>{channel.models.length}</Badge>
                </h2>
                <PortalTable
                  data={channel.models}
                  columns={[
                    {
                      id: 'model',
                      header: t('portal.model'),
                      cell: ({ row }) => {
                        const matched = matchPersonalQuotasForModel(row.original.id, personalQuotasList);
                        return (
                          <div className='flex max-w-80 items-start gap-2.5'>
                            <ModelIcon name={row.original.icon} />
                            <div className='min-w-0 flex-1'>
                              <button
                                type='button'
                                className='text-left font-mono text-xs underline-offset-4 hover:underline'
                                onClick={async () => {
                                  try {
                                    await navigator.clipboard.writeText(row.original.id);
                                    toast.success(t('portal.copied'));
                                  } catch {
                                    toast.error(t('portal.copyFailed'));
                                  }
                                }}
                              >
                                {row.original.id}
                              </button>
                              <p className='mt-0.5 text-sm font-medium'>{row.original.name}</p>
                              {matched.length > 0 && (
                                <PersonalModelQuotaList
                                  quotas={matched}
                                  nowMs={nowMs}
                                  showKeyName={hasMultipleQuotaKeys}
                                  currencyCode={currencyCode}
                                  compact
                                  testId={`raw-personal-model-quotas-${row.original.id}`}
                                />
                              )}
                            </div>
                          </div>
                        );
                      },
                    },
                    {
                      id: 'capabilities',
                      header: t('portal.allTypes'),
                      cell: ({ row }) => (
                        <div className='flex flex-wrap gap-1'>
                          <Badge variant='secondary'>{row.original.type}</Badge>
                          {row.original.vision && <Badge variant='outline'>Vision</Badge>}
                          {row.original.toolCall && <Badge variant='outline'>Tool call</Badge>}
                          {row.original.reasoning && <Badge variant='outline'>Reasoning</Badge>}
                        </div>
                      ),
                    },
                    {
                      id: 'context',
                      header: t('portal.context'),
                      cell: ({ row }) => (
                        <span className='font-mono text-xs tabular-nums'>
                          {row.original.contextLength?.toLocaleString() || '—'} / {row.original.maxOutputTokens?.toLocaleString() || '—'}
                        </span>
                      ),
                    },
                    {
                      id: 'example',
                      header: t('portal.actions'),
                      cell: ({ row }) => (
                        <Button variant='outline' size='sm' onClick={() => setExample({ model: row.original, channelID: channel.id })}>
                          {t('portal.example')}
                        </Button>
                      ),
                    },
                  ]}
                />
              </section>
            ))
          ) : (
            <p className='text-muted-foreground text-sm'>{t('portal.noMatches')}</p>
          )}
        </CollapsibleContent>
      </Collapsible>

      {example && (
        <Dialog
          open
          onOpenChange={(open) => {
            if (!open) setExample(null);
          }}
        >
          <DialogContent className='max-h-[90dvh] overflow-y-auto sm:max-w-4xl'>
            <DialogHeader>
              <DialogTitle>{example.model.name}</DialogTitle>
            </DialogHeader>
            <QuickStart keys={keys.data?.keys.items || []} initialModel={example.model} channelID={example.channelID} />
          </DialogContent>
        </Dialog>
      )}
    </div>
  );
}
