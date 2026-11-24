import { useQuery } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import { ArrowRight } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { useAuthStore } from '@/stores/authStore';
import { Button } from '@/components/ui/button';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { useSystemStatus } from '@/features/auth/data/initialization';
import { fetchPublicSkillsIndex } from './data';
import { SkillsCatalogueView } from './skills-catalogue';

export default function PublicSkillsPage() {
  const { t } = useTranslation();
  const hasToken = useAuthStore((s) => Boolean(s.auth.accessToken));
  const { data: systemStatus } = useSystemStatus();
  const brandName = systemStatus?.brandName?.trim() || 'AxonHub';

  const skillsQuery = useQuery({
    queryKey: ['public-skills-index'],
    queryFn: fetchPublicSkillsIndex,
    retry: false,
    staleTime: 60_000,
  });

  return (
    <div className='bg-background text-foreground flex min-h-[100dvh] flex-col'>
      <header className='border-border/60 bg-background/95 sticky top-0 z-30 border-b backdrop-blur-sm'>
        <div className='mx-auto flex h-14 max-w-5xl items-center justify-between px-4 sm:px-6'>
          <Link to={hasToken ? '/portal' : '/sign-in'} className='flex items-center gap-2.5 text-sm font-semibold'>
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
            <Button asChild variant='outline' size='sm' className='h-9'>
              <Link to={hasToken ? '/portal' : '/sign-in'}>
                <span>{hasToken ? t('portal.backToPortal') : t('registration.signIn')}</span>
                <ArrowRight className='ml-1.5 size-3.5' aria-hidden='true' />
              </Link>
            </Button>
            <LanguageSwitch />
            <ThemeSwitch />
          </div>
        </div>
      </header>

      <main id='main-content' className='mx-auto w-full max-w-5xl flex-1 px-4 py-8 sm:px-6 sm:py-12'>
        <SkillsCatalogueView
          skills={skillsQuery.data ?? []}
          isLoading={skillsQuery.isLoading}
          error={skillsQuery.error}
          onRetry={() => void skillsQuery.refetch()}
        />
      </main>
    </div>
  );
}
