import { useEffect, useMemo, useState, type ComponentType } from 'react';
import { Link } from '@tanstack/react-router';
import * as Icons from '@lobehub/icons';
import { ArrowUpRight, ChevronDown, RotateCcw, Search } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { cn } from '@/lib/utils';
import {
  KEYS_QUERY,
  MODEL_CHANNELS_QUERY,
  POOL_QUOTAS_QUERY,
  type PortalKey,
  type PortalModel,
  type PortalModelChannel,
  type PortalSeriesQuota,
  usePortalQuery,
} from './data';
import { PortalEmpty, PortalError, usePortalGroup } from './layout';
import { PoolQuotaLedger } from './pool-quota-ledger';
import {
  deriveSeriesCapabilities,
  type ModelCapabilityTag,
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
  { id: 'tier', labelKey: 'portal.groupByTier' },
  { id: 'family', labelKey: 'portal.groupByFamily' },
  { id: 'flat', labelKey: 'portal.groupByFlat' },
];
const CAPABILITY_FILTERS: { id: 'all' | ModelCapabilityTag; labelKey: string }[] = [
  { id: 'all', labelKey: 'portal.capabilityAll' },
  { id: 'daily', labelKey: 'portal.capabilityDaily' },
  { id: 'multimodal', labelKey: 'portal.capabilityMultimodal' },
  { id: 'reasoning', labelKey: 'portal.capabilityReasoning' },
  { id: 'coding', labelKey: 'portal.capabilityCoding' },
  { id: 'long_context', labelKey: 'portal.capabilityLongContext' },
  { id: 'fast', labelKey: 'portal.capabilityFast' },
];

export default function PortalModels() {
  const { t } = useTranslation();
  const group = usePortalGroup();
  const [search, setSearch] = useState('');
  const [debounced, setDebounced] = useState('');
  const [statusFilter, setStatusFilter] = useState<(typeof AVAILABILITY_FILTERS)[number]>('all');
  const [capabilityFilter, setCapabilityFilter] = useState<'all' | ModelCapabilityTag>('all');
  const [groupMode, setGroupMode] = useState<ModelGroupMode>('tier');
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
    !!group && showRawModels
  );

  const allSeries = poolQuotas.data?.poolQuotas ?? [];

  const filteredSeries = useMemo(() => {
    const q = debounced.trim().toLowerCase();
    return allSeries.filter((item) => {
      if (statusFilter !== 'all' && item.availability !== statusFilter) return false;
      if (capabilityFilter !== 'all' && !deriveSeriesCapabilities(item).includes(capabilityFilter)) return false;
      if (!q) return true;
      const haystack = `${item.title} ${item.subtitle} ${item.badge} ${item.whenToUse} ${item.expectedQuota} ${item.models.join(' ')}`.toLowerCase();
      return haystack.includes(q);
    });
  }, [allSeries, debounced, statusFilter, capabilityFilter]);

  const hasActiveFilters = statusFilter !== 'all' || capabilityFilter !== 'all' || search.trim() !== '';

  if (!group) return <PortalEmpty title={t('portal.noGroups')} description={t('portal.noGroupsHelp')} />;
  if (!group.member) return <PortalEmpty title={t('portal.noModels')} description={t('portal.noModelsHelp')} />;

  const cloudMediaRows = [
    {
      id: 'image',
      title: t('portal.cloudMediaImageTitle'),
      models: t('portal.cloudMediaImageModels'),
      desc: t('portal.cloudMediaImageDesc'),
    },
    {
      id: 'tts',
      title: t('portal.cloudMediaTtsTitle'),
      models: t('portal.cloudMediaTtsModels'),
      desc: t('portal.cloudMediaTtsDesc'),
    },
    {
      id: '3d',
      title: t('portal.cloudMedia3dTitle'),
      models: t('portal.cloudMedia3dModels'),
      desc: t('portal.cloudMedia3dDesc'),
    },
  ];

  return (
    <div className='space-y-8'>
      <header className='space-y-2'>
        <h1 className='text-foreground text-2xl leading-[1.26] font-semibold tracking-normal sm:text-[28px]'>
          {t('portal.modelSeriesHeading')}
        </h1>
        <p className='text-muted-foreground max-w-[38ic] text-sm leading-[1.7]'>{t('portal.modelSeriesSubtitle')}</p>
      </header>

      {/* Multi-Dimensional Filter & Grouping Toolbar (Google AI Studio + Relevance AI precedent) */}
      <div className='space-y-3'>
        <div className='flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between'>
          {/* Grouping Mode + Availability Filter */}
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

        {/* Capability Capsule Row + Match Counter */}
        <div className='flex flex-wrap items-center justify-between gap-2.5'>
          <div
            role='tablist'
            aria-label={t('portal.capabilityAll')}
            data-testid='model-capability-filters'
            className='flex flex-wrap items-center gap-1.5'
          >
            {CAPABILITY_FILTERS.map((cap) => {
              const active = capabilityFilter === cap.id;
              return (
                <button
                  key={cap.id}
                  type='button'
                  role='tab'
                  aria-selected={active}
                  onClick={() => setCapabilityFilter(cap.id)}
                  className={cn(
                    'min-h-8 rounded-full border px-3 text-xs font-medium transition-colors',
                    active
                      ? 'border-foreground bg-foreground text-background'
                      : 'border-border/80 bg-background text-muted-foreground hover:text-foreground'
                  )}
                >
                  {t(cap.labelKey)}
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
                  setCapabilityFilter('all');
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

      {/* Primary Protagonist: Grouped Dynamic Series & Cropped Quota Ledger */}
      {poolQuotas.error ? (
        <PortalError error={poolQuotas.error} retry={() => void poolQuotas.refetch()} />
      ) : poolQuotas.isLoading ? (
        <div className='space-y-3'>
          {[0, 1, 2, 3, 4].map((i) => (
            <Skeleton key={i} className='h-20 w-full' />
          ))}
        </div>
      ) : (
        <PoolQuotaLedger series={filteredSeries} groupMode={groupMode} showSpecChips />
      )}

      {/* Cloud-Managed Multimodal Media Directory Section (hairline ledger, zero card wall) */}
      <section aria-labelledby='cloud-media-heading' data-testid='cloud-media-section' className='space-y-3 pt-2'>
        <div className='flex flex-wrap items-end justify-between gap-2'>
          <div className='space-y-1'>
            <div className='flex items-center gap-2'>
              <h2 id='cloud-media-heading' className='text-foreground text-sm font-semibold'>
                {t('portal.cloudMediaSectionTitle')}
              </h2>
              <span className='bg-secondary text-secondary-foreground rounded-full px-2 py-0.5 font-mono text-[11px]'>
                cloud-media
              </span>
            </div>
            <p className='text-muted-foreground max-w-[44ic] text-xs leading-relaxed'>{t('portal.cloudMediaSectionSubtitle')}</p>
          </div>
          <Link
            to='/portal/skills'
            className='text-primary inline-flex min-h-8 items-center gap-1 text-xs font-medium underline-offset-4 hover:underline sm:text-sm'
          >
            <span>{t('portal.browseSkills')}</span>
            <ArrowUpRight className='size-3.5' aria-hidden='true' />
          </Link>
        </div>

        <div className='border-border/70 divide-border/60 divide-y border-y'>
          {cloudMediaRows.map((row) => (
            <div
              key={row.id}
              className='grid gap-2 py-3.5 md:grid-cols-[minmax(0,1fr)_minmax(220px,280px)] md:items-center md:gap-8'
            >
              <div className='min-w-0 space-y-1'>
                <div className='flex flex-wrap items-baseline gap-x-2.5 gap-y-1'>
                  <h3 className='text-foreground text-sm font-semibold'>{row.title}</h3>
                  <span className='text-muted-foreground font-mono text-xs'>{row.models}</span>
                </div>
                <p className='text-muted-foreground max-w-[38ic] text-xs leading-relaxed sm:text-sm'>{row.desc}</p>
              </div>
              <div className='flex items-center gap-1.5 text-xs md:justify-end'>
                <span className='bg-primary size-2 rounded-full' aria-hidden='true' />
                <span className='text-muted-foreground font-medium'>{t('portal.cloudMediaLiveTag')}</span>
              </div>
            </div>
          ))}
        </div>
      </section>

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
                      cell: ({ row }) => (
                        <div className='flex max-w-80 items-start gap-2.5'>
                          <ModelIcon name={row.original.icon} />
                          <div className='min-w-0'>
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
                          </div>
                        </div>
                      ),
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
