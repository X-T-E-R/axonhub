import { useMemo, useState } from 'react';
import { format } from 'date-fns';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { CheckCircle2, Clock, MessageSquareReply, RotateCcw, Search, Send } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { Textarea } from '@/components/ui/textarea';
import { cn } from '@/lib/utils';
import type { PortalFeedbackCategory, PortalFeedbackRecord } from './feedback-dialog';
import { patchAdminPortalFeedback } from './admin-usage-api';
import { cohortLabelKey } from './portal-helpers';

interface AdminFeedbackPanelProps {
  items: PortalFeedbackRecord[];
  isLoading: boolean;
  error: unknown;
  onRetry: () => void;
}

type FeedbackFilter = 'all' | 'open' | 'resolved';

function formatTimestamp(iso: string): string {
  try {
    return format(new Date(iso), 'yyyy-MM-dd HH:mm');
  } catch {
    return iso;
  }
}

export function AdminFeedbackPanel({ items, isLoading, error, onRetry }: AdminFeedbackPanelProps) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [statusFilter, setStatusFilter] = useState<FeedbackFilter>('all');
  const [search, setSearch] = useState('');
  const [draftReplies, setDraftReplies] = useState<Record<string, string>>({});

  const updateMutation = useMutation({
    mutationFn: ({ id, status, adminReply }: { id: string; status?: 'open' | 'resolved'; adminReply?: string }) =>
      patchAdminPortalFeedback(id, { status, adminReply }),
    onSuccess: (updated) => {
      setDraftReplies((prev) => ({ ...prev, [updated.id]: updated.adminReply ?? '' }));
      void queryClient.invalidateQueries({ queryKey: ['portal-admin-feedback'] });
      toast.success(
        updated.status === 'resolved'
          ? t('portal.adminUsage.feedbackResolvedToast')
          : t('portal.adminUsage.feedbackUpdatedToast')
      );
    },
    onError: (err: Error) => {
      toast.error(err.message || t('portal.loadError'));
    },
  });

  const categoryLabels: Record<PortalFeedbackCategory, string> = {
    install: t('portal.feedback.catInstall'),
    model: t('portal.feedback.catModel'),
    codex_harness: t('portal.feedback.catCodexHarness'),
    suggestion: t('portal.feedback.catSuggestion'),
  };

  const openCount = useMemo(() => items.filter((it) => it.status === 'open').length, [items]);
  const resolvedCount = useMemo(() => items.filter((it) => it.status === 'resolved').length, [items]);

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    return items.filter((it) => {
      if (statusFilter !== 'all' && it.status !== statusFilter) return false;
      if (!q) return true;
      return `${it.userName} ${it.userEmail} ${it.content} ${it.contact ?? ''} ${it.adminReply ?? ''}`
        .toLowerCase()
        .includes(q);
    });
  }, [items, statusFilter, search]);

  if (error) {
    return (
      <div role='alert' className='border-destructive/40 bg-card space-y-3 rounded-xl border p-5'>
        <p className='text-sm font-semibold'>{t('portal.loadError')}</p>
        <p className='text-muted-foreground text-xs'>{error instanceof Error ? error.message : ''}</p>
        <Button variant='outline' size='sm' onClick={onRetry}>
          {t('portal.retry')}
        </Button>
      </div>
    );
  }

  return (
    <div data-testid='admin-feedback-panel' className='space-y-5'>
      {/* Toolbar */}
      <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
        <div role='tablist' aria-label={t('portal.status')} className='flex flex-wrap items-center gap-1.5'>
          {(
            [
              { id: 'all', label: `${t('common.all')} (${items.length})` },
              { id: 'open', label: `${t('portal.feedback.statusOpen')} (${openCount})` },
              { id: 'resolved', label: `${t('portal.feedback.statusResolved')} (${resolvedCount})` },
            ] as const
          ).map((tab) => (
            <button
              key={tab.id}
              type='button'
              role='tab'
              aria-selected={statusFilter === tab.id}
              data-testid={`feedback-filter-${tab.id}`}
              onClick={() => setStatusFilter(tab.id)}
              className={cn(
                'min-h-8 rounded-full border px-3 text-xs font-medium tabular-nums transition-colors',
                statusFilter === tab.id
                  ? 'border-foreground bg-foreground text-background'
                  : 'border-border/80 bg-background text-muted-foreground hover:text-foreground'
              )}
            >
              {tab.label}
            </button>
          ))}
        </div>

        <div className='relative w-full sm:w-64'>
          <Search
            className='text-muted-foreground pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2'
            aria-hidden='true'
          />
          <Input
            aria-label={t('portal.adminUsage.feedbackSearchPlaceholder')}
            placeholder={t('portal.adminUsage.feedbackSearchPlaceholder')}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            className='bg-background h-9 pl-9 text-sm'
          />
        </div>
      </div>

      {/* Feedback list */}
      {isLoading ? (
        <div className='space-y-3'>
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className='h-32 w-full rounded-xl' />
          ))}
        </div>
      ) : filtered.length === 0 ? (
        <div className='border-border/70 border-y py-12 text-center'>
          <p className='text-muted-foreground text-sm'>{t('portal.adminUsage.feedbackEmpty')}</p>
        </div>
      ) : (
        <ul className='space-y-4'>
          {filtered.map((item) => {
            const resolved = item.status === 'resolved';
            const draft = draftReplies[item.id] ?? item.adminReply ?? '';
            const cohortKey = cohortLabelKey(item.cohort);
            const cohortText = cohortKey ? t(cohortKey) : item.cohort || '';
            const isSaving = updateMutation.isPending && updateMutation.variables?.id === item.id;

            return (
              <li
                key={item.id}
                data-testid={`admin-feedback-item-${item.id}`}
                className='border-border/75 bg-card/70 space-y-3 rounded-xl border p-4 sm:p-5'
              >
                {/* Header */}
                <div className='flex flex-wrap items-center justify-between gap-2'>
                  <div className='flex flex-wrap items-center gap-2'>
                    <span className='text-foreground text-sm font-semibold'>{item.userName || item.userEmail}</span>
                    <span className='text-muted-foreground font-mono text-xs'>{item.userEmail}</span>
                    {cohortText && (
                      <span className='bg-secondary text-secondary-foreground rounded-full px-2 py-0.5 text-[11px] font-medium'>
                        {cohortText}
                      </span>
                    )}
                    <span className='border-border/80 bg-background text-muted-foreground rounded border px-2 py-0.5 text-[11px]'>
                      {categoryLabels[item.category] || item.category}
                    </span>
                    <span
                      className={cn(
                        'inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-medium',
                        resolved
                          ? 'border-emerald-700/25 bg-emerald-500/10 text-emerald-900 dark:border-emerald-400/30 dark:text-emerald-300'
                          : 'border-amber-700/25 bg-amber-500/10 text-amber-900 dark:border-amber-400/30 dark:text-amber-300'
                      )}
                    >
                      {resolved ? (
                        <CheckCircle2 className='size-3' aria-hidden='true' />
                      ) : (
                        <Clock className='size-3' aria-hidden='true' />
                      )}
                      <span>{resolved ? t('portal.feedback.statusResolved') : t('portal.feedback.statusOpen')}</span>
                    </span>
                  </div>
                  <time className='text-muted-foreground font-mono text-xs tabular-nums'>
                    {formatTimestamp(item.createdAt)}
                  </time>
                </div>

                {/* Member content */}
                <p className='text-foreground text-sm leading-relaxed whitespace-pre-wrap break-words'>{item.content}</p>
                {item.contact && (
                  <p className='text-muted-foreground text-xs'>
                    {t('portal.adminUsage.feedbackContactPrefix')} {item.contact}
                  </p>
                )}

                {/* Existing admin reply indicator */}
                {item.adminReply && (
                  <div className='border-primary/25 bg-primary/5 space-y-1 rounded-lg border px-3 py-2 text-xs'>
                    <div className='text-primary flex items-center gap-1 font-semibold'>
                      <MessageSquareReply className='size-3.5' aria-hidden='true' />
                      <span>{t('portal.feedback.adminReplyLabel')}</span>
                    </div>
                    <p className='text-foreground leading-relaxed whitespace-pre-wrap break-words'>{item.adminReply}</p>
                  </div>
                )}

                {/* Inline reply composer */}
                <div className='border-border/60 space-y-2.5 border-t pt-3'>
                  <Textarea
                    rows={2}
                    maxLength={2000}
                    aria-label={t('portal.adminUsage.feedbackReplyPlaceholder')}
                    placeholder={t('portal.adminUsage.feedbackReplyPlaceholder')}
                    data-testid={`admin-feedback-reply-input-${item.id}`}
                    value={draft}
                    onChange={(e) => setDraftReplies((prev) => ({ ...prev, [item.id]: e.target.value }))}
                    className='bg-background resize-y text-sm'
                  />
                  <div className='flex flex-wrap items-center justify-end gap-2'>
                    {resolved ? (
                      <Button
                        type='button'
                        variant='outline'
                        size='sm'
                        disabled={isSaving}
                        onClick={() => updateMutation.mutate({ id: item.id, status: 'open', adminReply: draft })}
                      >
                        <RotateCcw className='mr-1.5 size-3.5' aria-hidden='true' />
                        <span>{t('portal.adminUsage.feedbackReopen')}</span>
                      </Button>
                    ) : (
                      <Button
                        type='button'
                        variant='outline'
                        size='sm'
                        disabled={isSaving}
                        onClick={() => updateMutation.mutate({ id: item.id, adminReply: draft })}
                      >
                        <span>{t('portal.adminUsage.feedbackSaveReplyOnly')}</span>
                      </Button>
                    )}

                    <Button
                      type='button'
                      size='sm'
                      data-testid={`admin-feedback-resolve-btn-${item.id}`}
                      disabled={isSaving}
                      onClick={() => updateMutation.mutate({ id: item.id, status: 'resolved', adminReply: draft })}
                    >
                      <Send className='mr-1.5 size-3.5' aria-hidden='true' />
                      <span>
                        {resolved
                          ? t('portal.adminUsage.feedbackUpdateReply')
                          : t('portal.adminUsage.feedbackReplyAndResolve')}
                      </span>
                    </Button>
                  </div>
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
