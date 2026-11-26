import { createContext, useContext, useState, type ReactNode } from 'react';
import { format } from 'date-fns';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { CheckCircle2, Clock, MessageSquareReply, Send } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { getTokenFromStorage, useAuthStore } from '@/stores/authStore';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '@/components/ui/sheet';
import { Skeleton } from '@/components/ui/skeleton';
import { Textarea } from '@/components/ui/textarea';
import { cn } from '@/lib/utils';

export type PortalFeedbackCategory = 'install' | 'model' | 'codex_harness' | 'suggestion';

export interface PortalFeedbackRecord {
  id: string;
  userId: number;
  userEmail: string;
  userName: string;
  cohort?: string;
  category: PortalFeedbackCategory;
  content: string;
  contact?: string;
  status: 'open' | 'resolved';
  adminReply?: string;
  createdAt: string;
  updatedAt: string;
}

interface PortalFeedbackContextValue {
  openFeedback: (category?: PortalFeedbackCategory) => void;
}

const PortalFeedbackContext = createContext<PortalFeedbackContextValue>({
  openFeedback: () => {},
});

export const usePortalFeedback = () => useContext(PortalFeedbackContext);

const FEEDBACK_CATEGORIES: { id: PortalFeedbackCategory; labelKey: string }[] = [
  { id: 'install', labelKey: 'portal.feedback.catInstall' },
  { id: 'model', labelKey: 'portal.feedback.catModel' },
  { id: 'codex_harness', labelKey: 'portal.feedback.catCodexHarness' },
  { id: 'suggestion', labelKey: 'portal.feedback.catSuggestion' },
];

async function fetchMyFeedback(): Promise<PortalFeedbackRecord[]> {
  const response = await fetch('/portal/feedback', {
    method: 'GET',
    headers: { Authorization: `Bearer ${getTokenFromStorage()}` },
    cache: 'no-store',
  });
  if (!response.ok) {
    const body = (await response.json().catch(() => ({}))) as { error?: { message?: string } };
    throw new Error(body.error?.message || `HTTP ${response.status}`);
  }
  const body = (await response.json()) as { items?: PortalFeedbackRecord[] };
  return Array.isArray(body.items) ? body.items : [];
}

async function postFeedback(payload: {
  category: PortalFeedbackCategory;
  content: string;
  contact: string;
}): Promise<PortalFeedbackRecord> {
  const response = await fetch('/portal/feedback', {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${getTokenFromStorage()}`,
    },
    body: JSON.stringify(payload),
    cache: 'no-store',
  });
  const body = (await response.json().catch(() => ({}))) as {
    item?: PortalFeedbackRecord;
    error?: { message?: string };
  };
  if (!response.ok || !body.item) {
    throw new Error(body.error?.message || `HTTP ${response.status}`);
  }
  return body.item;
}

function formatFeedbackTime(iso: string): string {
  try {
    return format(new Date(iso), 'MM-dd HH:mm');
  } catch {
    return iso;
  }
}

export function PortalFeedbackProvider({ children }: { children: ReactNode }) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const userID = useAuthStore((s) => s.auth.user?.id);
  const [open, setOpen] = useState(false);
  const [category, setCategory] = useState<PortalFeedbackCategory>('install');
  const [content, setContent] = useState('');
  const [contact, setContact] = useState('');

  const openFeedback = (defaultCategory?: PortalFeedbackCategory) => {
    if (defaultCategory) setCategory(defaultCategory);
    setOpen(true);
  };

  const historyQuery = useQuery({
    queryKey: ['portal-feedback-mine', userID],
    queryFn: fetchMyFeedback,
    enabled: open && Boolean(userID),
    staleTime: 0,
  });

  const submitMutation = useMutation({
    mutationFn: () => postFeedback({ category, content: content.trim(), contact: contact.trim() }),
    onSuccess: () => {
      setContent('');
      void queryClient.invalidateQueries({ queryKey: ['portal-feedback-mine'] });
      toast.success(t('portal.feedback.submittedToast'));
    },
    onError: (err: Error) => {
      toast.error(err.message || t('portal.loadError'));
    },
  });

  const canSubmit = content.trim().length >= 5 && !submitMutation.isPending;
  const items = historyQuery.data ?? [];

  const categoryLabelMap: Record<PortalFeedbackCategory, string> = {
    install: t('portal.feedback.catInstall'),
    model: t('portal.feedback.catModel'),
    codex_harness: t('portal.feedback.catCodexHarness'),
    suggestion: t('portal.feedback.catSuggestion'),
  };

  return (
    <PortalFeedbackContext.Provider value={{ openFeedback }}>
      {children}
      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent
          side='right'
          data-testid='portal-feedback-sheet'
          className='bg-background flex w-full flex-col gap-0 overflow-y-auto p-0 sm:max-w-lg'
        >
          <SheetHeader className='border-border/65 space-y-1.5 border-b px-5 py-4 text-left sm:px-6'>
            <SheetTitle className='text-foreground text-base font-semibold'>{t('portal.feedback.title')}</SheetTitle>
            <SheetDescription className='text-muted-foreground text-xs leading-relaxed'>
              {t('portal.feedback.subtitle')}
            </SheetDescription>
          </SheetHeader>

          <div className='flex-1 space-y-6 px-5 py-5 sm:px-6'>
            <form
              className='space-y-4'
              onSubmit={(e) => {
                e.preventDefault();
                if (canSubmit) submitMutation.mutate();
              }}
            >
              <div className='space-y-2'>
                <Label>{t('portal.feedback.categoryLabel')}</Label>
                <div
                  role='radiogroup'
                  aria-label={t('portal.feedback.categoryLabel')}
                  data-testid='portal-feedback-categories'
                  className='flex flex-wrap gap-1.5'
                >
                  {FEEDBACK_CATEGORIES.map((cat) => {
                    const active = category === cat.id;
                    return (
                      <button
                        key={cat.id}
                        type='button'
                        role='radio'
                        aria-checked={active}
                        data-testid={`feedback-cat-${cat.id}`}
                        onClick={() => setCategory(cat.id)}
                        className={cn(
                          'min-h-8 rounded-full border px-3 text-xs font-medium transition-colors',
                          active
                            ? 'border-foreground bg-foreground text-background'
                            : 'border-border/80 bg-secondary/50 text-muted-foreground hover:text-foreground'
                        )}
                      >
                        {t(cat.labelKey)}
                      </button>
                    );
                  })}
                </div>
              </div>

              <div className='space-y-2'>
                <div className='flex items-center justify-between gap-2'>
                  <Label htmlFor='portal-feedback-content'>{t('portal.feedback.contentLabel')}</Label>
                  <span className='text-muted-foreground font-mono text-[11px] tabular-nums'>
                    {content.trim().length} / 2000
                  </span>
                </div>
                <Textarea
                  id='portal-feedback-content'
                  data-testid='portal-feedback-textarea'
                  rows={4}
                  minLength={5}
                  maxLength={2000}
                  required
                  value={content}
                  onChange={(e) => setContent(e.target.value)}
                  placeholder={t('portal.feedback.contentPlaceholder')}
                  className='bg-background resize-y text-sm leading-relaxed'
                />
              </div>

              <div className='space-y-2'>
                <Label htmlFor='portal-feedback-contact'>{t('portal.feedback.contactLabel')}</Label>
                <Input
                  id='portal-feedback-contact'
                  data-testid='portal-feedback-contact'
                  maxLength={100}
                  value={contact}
                  onChange={(e) => setContact(e.target.value)}
                  placeholder={t('portal.feedback.contactPlaceholder')}
                  className='bg-background h-9 text-sm'
                />
              </div>

              <div className='flex items-center justify-between gap-3 pt-1'>
                <span className='text-muted-foreground text-xs'>{t('portal.feedback.autoRedactHint')}</span>
                <Button
                  type='submit'
                  size='sm'
                  className='h-9 shrink-0 px-4 text-sm font-medium'
                  data-testid='portal-feedback-submit'
                  disabled={!canSubmit}
                >
                  <Send className='mr-1.5 size-3.5' aria-hidden='true' />
                  <span>{submitMutation.isPending ? t('common.buttons.processing') : t('portal.feedback.submitBtn')}</span>
                </Button>
              </div>
            </form>

            <section aria-labelledby='portal-feedback-history-heading' className='border-border/65 space-y-3 border-t pt-5'>
              <div className='flex items-center justify-between gap-2'>
                <h3 id='portal-feedback-history-heading' className='text-foreground text-sm font-semibold'>
                  {t('portal.feedback.historyTitle')}
                </h3>
                {items.length > 0 && (
                  <span className='text-muted-foreground font-mono text-xs tabular-nums'>{items.length}</span>
                )}
              </div>

              {historyQuery.isLoading ? (
                <div className='space-y-2.5'>
                  <Skeleton className='h-16 w-full' />
                  <Skeleton className='h-16 w-full' />
                </div>
              ) : items.length === 0 ? (
                <p className='text-muted-foreground py-4 text-xs leading-relaxed'>{t('portal.feedback.historyEmpty')}</p>
              ) : (
                <ul className='space-y-3' data-testid='portal-feedback-history'>
                  {items.map((item) => {
                    const resolved = item.status === 'resolved';
                    return (
                      <li
                        key={item.id}
                        data-testid='portal-feedback-history-item'
                        className='border-border/75 bg-card space-y-2 rounded-lg border p-3.5 text-xs'
                      >
                        <div className='flex flex-wrap items-center justify-between gap-2'>
                          <div className='flex items-center gap-1.5'>
                            <span className='bg-secondary text-foreground rounded px-2 py-0.5 text-[11px] font-medium'>
                              {categoryLabelMap[item.category] || item.category}
                            </span>
                            <span
                              className={cn(
                                'inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-medium',
                                resolved
                                  ? 'border-emerald-700/25 bg-emerald-500/10 text-emerald-900 dark:border-emerald-400/30 dark:text-emerald-300'
                                  : 'border-border/80 bg-secondary/60 text-muted-foreground'
                              )}
                            >
                              {resolved ? (
                                <CheckCircle2 className='size-3' aria-hidden='true' />
                              ) : (
                                <Clock className='size-3' aria-hidden='true' />
                              )}
                              <span>
                                {resolved ? t('portal.feedback.statusResolved') : t('portal.feedback.statusOpen')}
                              </span>
                            </span>
                          </div>
                          <time className='text-muted-foreground font-mono text-[11px] tabular-nums'>
                            {formatFeedbackTime(item.createdAt)}
                          </time>
                        </div>

                        <p className='text-foreground leading-relaxed whitespace-pre-wrap break-words'>{item.content}</p>

                        {item.adminReply && (
                          <div
                            data-testid='portal-feedback-admin-reply'
                            className='border-primary/25 bg-primary/5 space-y-1 rounded-md border px-3 py-2'
                          >
                            <div className='text-primary flex items-center gap-1 text-[11px] font-semibold'>
                              <MessageSquareReply className='size-3.5' aria-hidden='true' />
                              <span>{t('portal.feedback.adminReplyLabel')}</span>
                            </div>
                            <p className='text-foreground leading-relaxed whitespace-pre-wrap break-words'>
                              {item.adminReply}
                            </p>
                          </div>
                        )}
                      </li>
                    );
                  })}
                </ul>
              )}
            </section>
          </div>
        </SheetContent>
      </Sheet>
    </PortalFeedbackContext.Provider>
  );
}
