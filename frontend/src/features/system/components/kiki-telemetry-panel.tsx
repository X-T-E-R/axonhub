import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { RefreshCw } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { PortalError } from '@/features/portal/layout';
import { PortalTable } from '@/features/portal/table';

interface KikiTelemetryBreakdownItem {
  key: string;
  count: number;
}

interface KikiTelemetryEventItem {
  id: number;
  projectID: number;
  apiKeyID: number;
  cohort: string;
  kikiVersion: string;
  os: string;
  arch: string;
  category: string;
  event: string;
  errorCode: string;
  statusCode: number;
  modelID: string;
  toolName: string;
  durationMs: number;
  messageRedacted: string;
  createdAt: string;
}

interface KikiTelemetrySummary {
  hours: number;
  totalCount: number;
  byErrorCode: KikiTelemetryBreakdownItem[];
  byModelID: KikiTelemetryBreakdownItem[];
  byKikiVersion: KikiTelemetryBreakdownItem[];
  byCohort: KikiTelemetryBreakdownItem[];
  recentEvents: KikiTelemetryEventItem[];
}

const KIKI_TELEMETRY_QUERY = `
  query KikiTelemetrySummary($hours: Int!, $cohort: String) {
    kikiTelemetrySummary(hours: $hours, cohort: $cohort) {
      hours
      totalCount
      byErrorCode { key count }
      byModelID { key count }
      byKikiVersion { key count }
      byCohort { key count }
      recentEvents {
        id projectID apiKeyID cohort kikiVersion os arch category event errorCode statusCode modelID toolName durationMs messageRedacted createdAt
      }
    }
  }
`;

function BreakdownList({ title, items }: { title: string; items: KikiTelemetryBreakdownItem[] }) {
  return (
    <div className='space-y-2'>
      <h4 className='text-muted-foreground text-xs font-medium'>{title}</h4>
      {items.length === 0 ? (
        <p className='text-muted-foreground text-xs'>—</p>
      ) : (
        <ul className='border-border/60 divide-border/50 divide-y border-y text-xs'>
          {items.slice(0, 6).map((item) => (
            <li key={item.key} className='flex items-center justify-between gap-2 py-1.5'>
              <span className='text-foreground truncate font-mono'>{item.key || '—'}</span>
              <span className='text-muted-foreground shrink-0 font-mono tabular-nums'>{item.count}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export function KikiTelemetryPanel() {
  const { t, i18n } = useTranslation();
  const [hours, setHours] = useState(24);
  const [cohort, setCohort] = useState('');

  const query = useQuery({
    queryKey: ['kiki-telemetry-summary', hours, cohort.trim()],
    queryFn: () =>
      graphqlRequest<{ kikiTelemetrySummary: KikiTelemetrySummary }>(KIKI_TELEMETRY_QUERY, {
        hours,
        cohort: cohort.trim() || null,
      }),
    staleTime: 30_000,
  });

  const summary = query.data?.kikiTelemetrySummary;

  return (
    <div className='space-y-5'>
      <div className='flex flex-wrap items-center justify-between gap-3'>
        <div className='flex flex-wrap items-center gap-2'>
          <select
            aria-label={t('portal.admin.telemetryWindow')}
            className='bg-background h-9 rounded-md border px-2.5 text-sm'
            value={hours}
            onChange={(e) => setHours(Number(e.target.value))}
          >
            <option value={6}>6h</option>
            <option value={24}>24h</option>
            <option value={72}>72h</option>
            <option value={168}>7d</option>
          </select>
          <Input
            aria-label={t('registration.cohort')}
            placeholder={t('portal.admin.telemetryCohortFilter')}
            className='h-9 w-44 text-sm'
            value={cohort}
            onChange={(e) => setCohort(e.target.value)}
          />
          {summary && (
            <span className='text-muted-foreground font-mono text-xs tabular-nums'>
              {t('portal.admin.telemetryTotal', { count: summary.totalCount })}
            </span>
          )}
        </div>
        <Button type='button' variant='outline' size='sm' onClick={() => void query.refetch()}>
          <RefreshCw className='mr-1.5 size-3.5' aria-hidden='true' />
          {t('common.refresh')}
        </Button>
      </div>

      {query.error ? (
        <PortalError error={query.error} retry={() => void query.refetch()} />
      ) : query.isLoading ? (
        <Skeleton className='h-64 w-full' />
      ) : summary ? (
        <div className='space-y-6'>
          <div className='grid gap-5 sm:grid-cols-2 lg:grid-cols-4'>
            <BreakdownList title={t('portal.admin.byErrorCode')} items={summary.byErrorCode} />
            <BreakdownList title={t('portal.admin.byModel')} items={summary.byModelID} />
            <BreakdownList title={t('portal.admin.byVersion')} items={summary.byKikiVersion} />
            <BreakdownList title={t('portal.admin.byCohort')} items={summary.byCohort} />
          </div>

          <div className='space-y-2'>
            <h4 className='text-foreground text-sm font-medium'>{t('portal.admin.recentTelemetryEvents')}</h4>
            {summary.recentEvents.length === 0 ? (
              <p className='text-muted-foreground border-border/70 border-y py-8 text-center text-sm'>
                {t('portal.admin.noTelemetryEvents')}
              </p>
            ) : (
              <PortalTable
                data={summary.recentEvents}
                columns={[
                  {
                    id: 'time',
                    header: t('portal.time'),
                    cell: ({ row }) => (
                      <span className='font-mono text-xs whitespace-nowrap tabular-nums'>
                        {new Date(row.original.createdAt).toLocaleString(i18n.language)}
                      </span>
                    ),
                  },
                  {
                    id: 'cohort',
                    header: t('registration.cohort'),
                    cell: ({ row }) =>
                      row.original.cohort ? (
                        <Badge variant='secondary' className='font-mono text-xs'>
                          {row.original.cohort}
                        </Badge>
                      ) : (
                        '—'
                      ),
                  },
                  {
                    id: 'client',
                    header: t('portal.admin.clientVersion'),
                    cell: ({ row }) => (
                      <span className='font-mono text-xs whitespace-nowrap'>
                        {row.original.kikiVersion || '—'} · {row.original.os}/{row.original.arch}
                      </span>
                    ),
                  },
                  {
                    id: 'error',
                    header: t('portal.admin.errorAndModel'),
                    cell: ({ row }) => (
                      <div className='space-y-0.5 font-mono text-xs'>
                        <div>
                          {row.original.errorCode || row.original.event}
                          {row.original.statusCode > 0 ? ` (${row.original.statusCode})` : ''}
                        </div>
                        {row.original.modelID && <div className='text-muted-foreground'>{row.original.modelID}</div>}
                      </div>
                    ),
                  },
                  {
                    id: 'message',
                    header: t('portal.admin.redactedMessage'),
                    cell: ({ row }) => (
                      <span className='text-muted-foreground block max-w-72 truncate text-xs' title={row.original.messageRedacted}>
                        {row.original.messageRedacted || '—'}
                      </span>
                    ),
                  },
                ]}
              />
            )}
          </div>
        </div>
      ) : null}
    </div>
  );
}
