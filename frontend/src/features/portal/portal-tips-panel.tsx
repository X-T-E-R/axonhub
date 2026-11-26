import { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { ArrowUpRight, ChevronDown } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible';
import { cn } from '@/lib/utils';
import type { PortalDocument, PortalOnboardingStep } from './data';

interface PortalTipsPanelProps {
  wechatSteps?: PortalOnboardingStep[];
  guides?: PortalDocument[];
  className?: string;
}

export function PortalTipsPanel({ wechatSteps = [], guides = [], className }: PortalTipsPanelProps) {
  const { t } = useTranslation();
  const [wechatOpen, setWechatOpen] = useState(false);
  const wechatGuide = guides.find((g) => g.slug.includes('wechat'));

  return (
    <section
      aria-labelledby='portal-tips-heading'
      data-testid='portal-tips-panel'
      className={cn('border-border/75 bg-card flex h-full flex-col rounded-xl border px-5 py-5 sm:px-6 sm:py-6', className)}
    >
      <div className='space-y-1'>
        <h2 id='portal-tips-heading' className='text-foreground text-base font-semibold sm:text-lg'>
          {t('portal.tips.title')}
        </h2>
        <p className='text-muted-foreground text-xs leading-relaxed sm:text-sm'>{t('portal.tips.subtitle')}</p>
      </div>

      <ol className='border-border/60 divide-border/55 mt-4 flex-1 divide-y border-t'>
        {/* Tip 1: WeChat Kiki Assistant (with inline 3-step toggle + guide jump) */}
        <li className='py-3.5'>
          <div className='flex items-start justify-between gap-3'>
            <div className='min-w-0 space-y-1'>
              <h3 className='text-foreground text-sm font-semibold'>{t('portal.tips.wechatTitle')}</h3>
              <p className='text-muted-foreground text-xs leading-relaxed'>{t('portal.tips.wechatDesc')}</p>
            </div>
            <Link
              to='/portal/guides'
              search={{ doc: wechatGuide?.slug || 'skills-and-wechat' }}
              className='text-primary inline-flex min-h-7 shrink-0 items-center gap-0.5 text-xs font-medium underline-offset-4 hover:underline'
            >
              <span>{t('portal.tips.openGuide')}</span>
              <ArrowUpRight className='size-3.5' aria-hidden='true' />
            </Link>
          </div>

          {wechatSteps.length > 0 && (
            <Collapsible open={wechatOpen} onOpenChange={setWechatOpen} className='mt-2'>
              <CollapsibleTrigger asChild>
                <button
                  type='button'
                  className='text-muted-foreground hover:text-foreground inline-flex min-h-7 items-center gap-1 text-xs font-medium transition-colors'
                >
                  <span>{t('portal.tips.wechatToggleSteps')}</span>
                  <ChevronDown
                    className={cn('size-3.5 transition-transform duration-200', wechatOpen && 'rotate-180')}
                    aria-hidden='true'
                  />
                </button>
              </CollapsibleTrigger>
              <CollapsibleContent className='CollapsibleContent'>
                <ol className='bg-secondary/55 mt-2 space-y-2 rounded-lg p-3'>
                  {wechatSteps.map((step, idx) => (
                    <li key={idx} className='flex gap-2.5 text-xs'>
                      <span className='text-primary shrink-0 font-mono font-semibold tabular-nums'>
                        {String(idx + 1).padStart(2, '0')}
                      </span>
                      <div className='min-w-0 space-y-0.5'>
                        <p className='text-foreground font-medium'>{step.title}</p>
                        <p className='text-muted-foreground leading-relaxed'>{step.description}</p>
                      </div>
                    </li>
                  ))}
                </ol>
              </CollapsibleContent>
            </Collapsible>
          )}
        </li>

        {/* Tip 2: OpenAI Codex Desktop / IDE with GPT */}
        <li className='flex items-start justify-between gap-3 py-3.5'>
          <div className='min-w-0 space-y-1'>
            <h3 className='text-foreground text-sm font-semibold'>{t('portal.tips.codexTitle')}</h3>
            <p className='text-muted-foreground text-xs leading-relaxed'>{t('portal.tips.codexDesc')}</p>
          </div>
          <Link
            to='/portal/guides'
            search={{ doc: 'codex-quickstart' }}
            className='text-primary inline-flex min-h-7 shrink-0 items-center gap-0.5 text-xs font-medium underline-offset-4 hover:underline'
          >
            <span>{t('portal.tips.openGuide')}</span>
            <ArrowUpRight className='size-3.5' aria-hidden='true' />
          </Link>
        </li>

        {/* Tip 3: DeepSeek-only Zotero / Immersive Translate / Python scripts */}
        <li className='flex items-start justify-between gap-3 py-3.5'>
          <div className='min-w-0 space-y-1'>
            <h3 className='text-foreground text-sm font-semibold'>{t('portal.tips.apiTitle')}</h3>
            <p className='text-muted-foreground text-xs leading-relaxed'>{t('portal.tips.apiDesc')}</p>
          </div>
          <Link
            to='/portal/guides'
            search={{ doc: 'translation-and-api' }}
            className='text-primary inline-flex min-h-7 shrink-0 items-center gap-0.5 text-xs font-medium underline-offset-4 hover:underline'
          >
            <span>{t('portal.tips.openGuide')}</span>
            <ArrowUpRight className='size-3.5' aria-hidden='true' />
          </Link>
        </li>

        {/* Tip 4: Shared pool rules & anti-ban redline */}
        <li className='flex items-start justify-between gap-3 py-3.5'>
          <div className='min-w-0 space-y-1'>
            <h3 className='text-foreground text-sm font-semibold'>{t('portal.tips.safetyTitle')}</h3>
            <p className='text-muted-foreground text-xs leading-relaxed'>{t('portal.tips.safetyDesc')}</p>
          </div>
          <Link
            to='/portal/guides'
            search={{ doc: 'why-kiki-and-rules' }}
            className='text-primary inline-flex min-h-7 shrink-0 items-center gap-0.5 text-xs font-medium underline-offset-4 hover:underline'
          >
            <span>{t('portal.tips.openGuide')}</span>
            <ArrowUpRight className='size-3.5' aria-hidden='true' />
          </Link>
        </li>
      </ol>
    </section>
  );
}
