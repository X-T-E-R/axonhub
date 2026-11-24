import { Link, useNavigate, useSearch } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { Skeleton } from '@/components/ui/skeleton';
import { cn } from '@/lib/utils';
import { CONTENT_QUERY, type PortalContent, usePortalQuery } from './data';
import { PortalEmpty, PortalError } from './layout';
import { PortalMarkdown } from './markdown';

export default function PortalGuides() {
  const { t } = useTranslation();
  const search = useSearch({ strict: false }) as { doc?: string; tab?: string };
  const navigate = useNavigate();
  const content = usePortalQuery<{ content: PortalContent }>('content', CONTENT_QUERY);

  if (content.error) return <PortalError error={content.error} retry={() => void content.refetch()} />;
  if (!content.data) return <Skeleton className='h-96 w-full' />;

  const { announcements, guides } = content.data.content;
  const documents = [...announcements, ...guides];
  const selected =
    documents.find((d) => d.slug === search.doc) || (search.tab === 'announcements' ? announcements[0] : guides[0]) || documents[0];

  return (
    <div className='space-y-8'>
      <header className='space-y-2'>
        <h1 className='text-foreground text-2xl leading-[1.26] font-semibold tracking-normal sm:text-[28px]'>
          {t('portal.guides')}
        </h1>
        <p className='text-muted-foreground max-w-[38ic] text-sm leading-relaxed'>{t('portal.guidesSubtitle')}</p>
      </header>

      {!selected ? (
        <PortalEmpty title={t('portal.noContent')} />
      ) : (
        <div className='grid min-w-0 gap-8 md:grid-cols-[220px_minmax(0,1fr)]'>
          <nav aria-label={t('portal.guides')} className='hidden space-y-6 md:block'>
            {[
              { title: t('portal.announcement'), docs: announcements },
              { title: t('portal.tutorial'), docs: guides },
            ]
              .filter((section) => section.docs.length > 0)
              .map((section) => (
                <div key={section.title} className='space-y-1.5'>
                  <h2 className='text-muted-foreground px-2.5 text-xs font-medium'>{section.title}</h2>
                  {section.docs.map((d) => (
                    <Link
                      key={d.slug}
                      to='/portal/guides'
                      search={{ doc: d.slug }}
                      className={cn(
                        'block rounded-lg px-2.5 py-2 text-sm transition-colors',
                        selected.slug === d.slug
                          ? 'bg-secondary text-foreground font-medium'
                          : 'text-muted-foreground hover:bg-secondary/60 hover:text-foreground'
                      )}
                    >
                      {d.title}
                    </Link>
                  ))}
                </div>
              ))}
          </nav>

          <article className='min-w-0 max-w-[40ic] space-y-5'>
            <select
              aria-label={t('portal.guideSelect')}
              className='bg-background border-border h-10 w-full rounded-lg border px-3 text-sm md:hidden'
              value={selected.slug}
              onChange={(e) => void navigate({ to: '/portal/guides', search: { doc: e.target.value } })}
            >
              {documents.map((d) => (
                <option key={d.slug} value={d.slug}>
                  {d.title}
                </option>
              ))}
            </select>
            <h2 className='border-border/70 border-b pb-3 text-xl leading-[1.3] font-semibold'>{selected.title}</h2>
            <PortalMarkdown key={selected.slug}>{selected.markdown}</PortalMarkdown>
          </article>
        </div>
      )}
    </div>
  );
}
