import { Link } from '@tanstack/react-router';
import { ArrowUpRight } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { useSystemStatus } from '@/features/auth/data/initialization';

interface EditorialAuthShellProps {
  children: React.ReactNode;
  title: string;
  subtitle?: string;
  footer?: React.ReactNode;
}

export function EditorialAuthShell({ children, title, subtitle, footer }: EditorialAuthShellProps) {
  const { t } = useTranslation();
  const { data: systemStatus } = useSystemStatus();
  const brandName = systemStatus?.brandName?.trim() || 'AxonHub';

  return (
    <div className='bg-background text-foreground flex min-h-[100dvh] flex-col'>
      <header className='border-border/60 border-b'>
        <div className='mx-auto flex h-14 max-w-5xl items-center justify-between px-4 sm:px-6'>
          <Link to='/sign-in' className='flex items-center gap-2.5 text-sm font-semibold tracking-tight'>
            <img
              src={systemStatus?.brandLogo || '/logo.jpg'}
              alt=''
              className='size-7 rounded-md object-cover'
              onError={(e) => {
                e.currentTarget.src = '/logo.jpg';
              }}
            />
            <span>{brandName}</span>
          </Link>
          <div className='flex items-center gap-2'>
            <Link
              to='/skills'
              className='text-muted-foreground hover:text-foreground inline-flex min-h-9 items-center gap-1 rounded-md px-2.5 text-sm font-medium transition-colors'
            >
              <span>{t('portal.skills')}</span>
              <ArrowUpRight className='size-3.5' aria-hidden='true' />
            </Link>
            <LanguageSwitch />
            <ThemeSwitch />
          </div>
        </div>
      </header>

      <main id='main-content' className='mx-auto flex w-full max-w-md flex-1 flex-col justify-center px-4 py-10 sm:px-6 sm:py-14'>
        <div className='space-y-6'>
          <div className='space-y-2'>
            <h1 className='text-foreground text-2xl leading-[1.26] font-semibold tracking-normal'>{title}</h1>
            {subtitle && <p className='text-muted-foreground text-sm leading-relaxed'>{subtitle}</p>}
          </div>

          <div className='border-border/70 bg-card rounded-xl border p-5 sm:p-7'>{children}</div>

          {footer && <div className='text-center text-sm'>{footer}</div>}
        </div>
      </main>
    </div>
  );
}
