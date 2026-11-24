import { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { ArrowRight, Check, Copy } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import type { PortalSkillItem } from './data';
import { selectFeaturedSkills } from './portal-helpers';

interface SkillsSpotlightProps {
  skills: PortalSkillItem[];
  className?: string;
}

export function SkillsSpotlight({ skills, className }: SkillsSpotlightProps) {
  const { t } = useTranslation();
  const [copiedSlug, setCopiedSlug] = useState<string | null>(null);
  const featured = selectFeaturedSkills(skills, 4);

  if (!featured.length) return null;

  async function copyPrompt(skill: PortalSkillItem) {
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
    <section
      aria-labelledby='portal-skills-spotlight-heading'
      data-testid='portal-skills-spotlight'
      className={cn('border-border/75 bg-card flex h-full flex-col rounded-xl border px-5 py-5 sm:px-6 sm:py-6', className)}
    >
      <div className='flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between'>
        <div className='space-y-1'>
          <h2 id='portal-skills-spotlight-heading' className='text-foreground text-base font-semibold sm:text-lg'>
            {t('portal.skillsSpotlightTitle')}
          </h2>
          <p className='text-muted-foreground max-w-[42ic] text-xs leading-relaxed sm:text-sm'>
            {t('portal.skillsSpotlightSubtitle')}
          </p>
        </div>

        <Link
          to='/portal/skills'
          data-testid='spotlight-browse-all'
          className='text-primary inline-flex min-h-9 shrink-0 items-center gap-1.5 text-sm font-medium underline-offset-4 hover:underline'
        >
          <span>{t('portal.skillsSpotlightBrowseAll', { count: skills.length })}</span>
          <ArrowRight className='size-4 shrink-0' aria-hidden='true' />
        </Link>
      </div>

      <div className='border-border/60 divide-border/55 mt-4 divide-y border-t'>
        {featured.map((skill) => {
          const isCopied = copiedSlug === skill.slug;
          return (
            <div
              key={skill.slug}
              data-testid={`spotlight-skill-${skill.slug}`}
              className='flex flex-col gap-3 py-3.5 sm:flex-row sm:items-center sm:justify-between sm:gap-6'
            >
              <div className='min-w-0 space-y-1'>
                <div className='flex flex-wrap items-baseline gap-x-2 gap-y-0.5'>
                  <h3 className='text-foreground text-sm font-semibold'>{skill.name}</h3>
                  {skill.category && (
                    <span className='bg-secondary text-secondary-foreground rounded-full px-2 py-0.5 text-[11px] font-medium'>
                      {skill.category}
                    </span>
                  )}
                </div>
                <p className='text-muted-foreground line-clamp-1 max-w-[44ic] text-xs leading-relaxed sm:text-sm'>
                  {skill.summary}
                </p>
              </div>

              <Button
                type='button'
                variant='outline'
                size='sm'
                data-testid={`spotlight-copy-${skill.slug}`}
                onClick={() => void copyPrompt(skill)}
                className='h-9 shrink-0 px-3.5 text-xs font-medium'
              >
                {isCopied ? (
                  <Check className='text-primary mr-1.5 size-3.5' aria-hidden='true' />
                ) : (
                  <Copy className='text-muted-foreground mr-1.5 size-3.5' aria-hidden='true' />
                )}
                <span>{isCopied ? t('portal.copied') : t('portal.copyAiInstallPrompt')}</span>
              </Button>
            </div>
          );
        })}
      </div>
    </section>
  );
}
