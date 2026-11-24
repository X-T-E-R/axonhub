import { useMemo, useState } from 'react';
import { Check, Copy, Download, Search } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { cn } from '@/lib/utils';
import type { PortalSkillItem } from './data';
import { formatSkillSize } from './portal-helpers';

interface SkillsCatalogueViewProps {
  skills: PortalSkillItem[];
  isLoading?: boolean;
  error?: unknown;
  onRetry?: () => void;
  hint?: string;
}

export function SkillsCatalogueView({ skills, isLoading, error, onRetry, hint }: SkillsCatalogueViewProps) {
  const { t } = useTranslation();
  const [selectedCategory, setSelectedCategory] = useState<string>('__all__');
  const [search, setSearch] = useState('');
  const [copiedSlug, setCopiedSlug] = useState<string | null>(null);

  const categories = useMemo(() => {
    const seen = new Set<string>();
    const list: string[] = [];
    for (const item of skills) {
      const cat = item.category?.trim();
      if (cat && !seen.has(cat)) {
        seen.add(cat);
        list.push(cat);
      }
    }
    return list;
  }, [skills]);

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    return skills.filter((item) => {
      if (selectedCategory !== '__all__' && item.category !== selectedCategory) return false;
      if (!q) return true;
      const haystack = `${item.name} ${item.slug} ${item.summary} ${item.category} ${(item.tags || []).join(' ')}`.toLowerCase();
      return haystack.includes(q);
    });
  }, [skills, selectedCategory, search]);

  async function copyInstallPrompt(skill: PortalSkillItem) {
    try {
      await navigator.clipboard.writeText(skill.aiInstallPrompt);
      setCopiedSlug(skill.slug);
      toast.success(t('portal.skillPromptCopied', { name: skill.name }));
      setTimeout(() => setCopiedSlug((prev) => (prev === skill.slug ? null : prev)), 2000);
    } catch {
      toast.error(t('portal.copyFailed'));
    }
  }

  return (
    <div className='space-y-7'>
      {/* Hallmark 11-Catalogue Inventory Header */}
      <header className='space-y-2.5'>
        <div className='text-muted-foreground flex flex-wrap items-center gap-2 text-xs font-medium tabular-nums'>
          <span>{t('portal.skillsCatalogueCount', { count: skills.length })}</span>
          <span aria-hidden='true'>·</span>
          <span>{t('portal.skillsCatalogueQualifier')}</span>
        </div>
        <h1 className='text-foreground text-2xl leading-[1.26] font-semibold tracking-normal sm:text-[28px]'>
          {t('portal.skillsTitle')}
        </h1>
        <p className='text-muted-foreground max-w-[38ic] text-sm leading-[1.7]'>
          {hint || t('portal.skillsSubtitle')}
        </p>
      </header>

      {/* Filter Pills & Search */}
      <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between'>
        <div role='tablist' aria-label={t('portal.skillCategories')} className='flex flex-wrap items-center gap-1.5'>
          <button
            type='button'
            role='tab'
            aria-selected={selectedCategory === '__all__'}
            onClick={() => setSelectedCategory('__all__')}
            className={cn(
              'min-h-9 rounded-full px-3.5 text-xs font-medium transition-colors sm:text-sm',
              selectedCategory === '__all__'
                ? 'bg-primary text-primary-foreground'
                : 'bg-secondary/75 text-muted-foreground hover:text-foreground'
            )}
          >
            {t('common.all')} ({skills.length})
          </button>
          {categories.map((cat) => {
            const active = selectedCategory === cat;
            return (
              <button
                key={cat}
                type='button'
                role='tab'
                aria-selected={active}
                onClick={() => setSelectedCategory(cat)}
                className={cn(
                  'min-h-9 rounded-full px-3.5 text-xs font-medium transition-colors sm:text-sm',
                  active
                    ? 'bg-primary text-primary-foreground'
                    : 'bg-secondary/75 text-muted-foreground hover:text-foreground'
                )}
              >
                {cat}
              </button>
            );
          })}
        </div>

        <div className='relative w-full sm:w-64'>
          <Search className='text-muted-foreground pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2' aria-hidden='true' />
          <Input
            aria-label={t('portal.searchSkills')}
            placeholder={t('portal.searchSkills')}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            className='bg-background h-10 pl-9 text-sm'
          />
        </div>
      </div>

      {/* Hairline-Separated Catalogue Rows */}
      {isLoading ? (
        <div className='space-y-4'>
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className='h-24 w-full' />
          ))}
        </div>
      ) : error ? (
        <div role='alert' className='border-destructive/40 bg-card space-y-3 rounded-xl border p-6'>
          <p className='text-foreground text-sm font-medium'>{t('portal.loadError')}</p>
          <p className='text-muted-foreground text-xs'>{error instanceof Error ? error.message : ''}</p>
          {onRetry && (
            <Button type='button' variant='outline' size='sm' onClick={onRetry}>
              {t('portal.retry')}
            </Button>
          )}
        </div>
      ) : filtered.length === 0 ? (
        <div className='border-border/70 border-y py-12 text-center'>
          <p className='text-muted-foreground text-sm'>{t('portal.noMatchingSkills')}</p>
        </div>
      ) : (
        <div className='border-border/70 divide-border/60 divide-y border-y'>
          {filtered.map((skill) => {
            const isCopied = copiedSlug === skill.slug;
            return (
              <article
                key={skill.slug}
                data-testid={`skill-row-${skill.slug}`}
                className='grid gap-4 py-5 md:grid-cols-[minmax(0,1fr)_auto] md:items-center md:gap-8'
              >
                <div className='min-w-0 space-y-2'>
                  <div className='flex flex-wrap items-baseline gap-x-2.5 gap-y-1'>
                    <h2 className='text-foreground text-base leading-[1.35] font-semibold'>{skill.name}</h2>
                    <code className='text-muted-foreground font-mono text-xs'>{skill.slug}</code>
                    {skill.category && (
                      <span className='bg-secondary text-secondary-foreground rounded-full px-2 py-0.5 text-[11px] font-medium'>
                        {skill.category}
                      </span>
                    )}
                  </div>

                  <p className='text-muted-foreground max-w-[38ic] text-sm leading-[1.65]'>{skill.summary}</p>

                  <div className='text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-xs tabular-nums'>
                    {skill.version && <span>v{skill.version}</span>}
                    <span>{formatSkillSize(skill.sizeBytes)}</span>
                    {skill.sha256 && <span title={skill.sha256}>SHA256 {skill.sha256.slice(0, 10)}</span>}
                    {skill.tags?.map((tag) => (
                      <span key={tag} className='text-foreground/80 font-sans'>
                        · {tag}
                      </span>
                    ))}
                  </div>
                </div>

                <div className='flex flex-wrap items-center gap-2 md:flex-nowrap'>
                  <Button
                    type='button'
                    onClick={() => void copyInstallPrompt(skill)}
                    className='h-10 px-4 text-sm font-medium'
                    data-testid={`copy-skill-prompt-${skill.slug}`}
                  >
                    {isCopied ? (
                      <Check className='mr-1.5 size-4' aria-hidden='true' />
                    ) : (
                      <Copy className='mr-1.5 size-4' aria-hidden='true' />
                    )}
                    <span>{isCopied ? t('portal.copied') : t('portal.copyAiInstallPrompt')}</span>
                  </Button>
                  <Button asChild variant='outline' className='h-10 px-3.5 text-sm'>
                    <a href={skill.downloadURL} download={`${skill.slug}.tgz`}>
                      <Download className='mr-1.5 size-4' aria-hidden='true' />
                      <span>.tgz</span>
                    </a>
                  </Button>
                </div>
              </article>
            );
          })}
        </div>
      )}
    </div>
  );
}
