import { useEffect, useMemo, useState, type ComponentType } from 'react';
import * as Icons from '@lobehub/icons';
import { ChevronDown, Search } from 'lucide-react';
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
import { QuickStart } from './quick-start';
import { PortalTable } from './table';

function ModelIcon({ name }: { name: string }) {
  const Icon = Object.prototype.hasOwnProperty.call(Icons, name)
    ? (Icons[name as keyof typeof Icons] as ComponentType<{ className?: string }>)
    : null;
  return Icon ? <Icon className='text-muted-foreground size-4 shrink-0' /> : null;
}

const AVAILABILITY_FILTERS = ['all', 'abundant', 'healthy', 'limited'] as const;

export default function PortalModels() {
  const { t } = useTranslation();
  const group = usePortalGroup();
  const [search, setSearch] = useState('');
  const [debounced, setDebounced] = useState('');
  const [statusFilter, setStatusFilter] = useState<(typeof AVAILABILITY_FILTERS)[number]>('all');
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

  const filteredSeries = useMemo(() => {
    const list = poolQuotas.data?.poolQuotas ?? [];
    const q = debounced.trim().toLowerCase();
    return list.filter((item) => {
      if (statusFilter !== 'all' && item.availability !== statusFilter) return false;
      if (!q) return true;
      const haystack = `${item.title} ${item.subtitle} ${item.badge} ${item.whenToUse} ${item.expectedQuota} ${item.models.join(' ')}`.toLowerCase();
      return haystack.includes(q);
    });
  }, [poolQuotas.data?.poolQuotas, debounced, statusFilter]);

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

      {/* Filter & Search Bar */}
      <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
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
                  'min-h-9 rounded-full px-3.5 text-xs font-medium transition-colors sm:text-sm',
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

        <div className='relative w-full sm:w-64'>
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

      {/* Primary Protagonist: Dynamic Series & Cropped Quota Ledger */}
      {poolQuotas.error ? (
        <PortalError error={poolQuotas.error} retry={() => void poolQuotas.refetch()} />
      ) : poolQuotas.isLoading ? (
        <div className='space-y-3'>
          {[0, 1, 2, 3, 4].map((i) => (
            <Skeleton key={i} className='h-20 w-full' />
          ))}
        </div>
      ) : (
        <PoolQuotaLedger series={filteredSeries} />
      )}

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
