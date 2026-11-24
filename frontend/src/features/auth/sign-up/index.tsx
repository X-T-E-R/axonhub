import { Link, useSearch } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { Skeleton } from '@/components/ui/skeleton';
import { EditorialAuthShell } from '../components/editorial-auth-shell';
import { useRegistrationStatus } from '../data/registration';
import { SignUpForm } from './components/sign-up-form';

export default function SignUp() {
  const { t } = useTranslation();
  const search = useSearch({ strict: false }) as { invite?: string };
  const status = useRegistrationStatus();

  return (
    <EditorialAuthShell
      title={t('registration.signUpTitle')}
      subtitle={t('registration.signUpSubtitle')}
      footer={
        <p className='text-muted-foreground'>
          {t('registration.alreadyHaveAccount')}{' '}
          <Link to='/sign-in' className='text-primary font-medium underline-offset-4 hover:underline'>
            {t('registration.signIn')}
          </Link>
        </p>
      }
    >
      {status.isLoading ? (
        <div className='space-y-4'>
          <Skeleton className='h-10 w-full' />
          <Skeleton className='h-10 w-full' />
          <Skeleton className='h-10 w-full' />
          <Skeleton className='h-10 w-full' />
        </div>
      ) : status.error ? (
        <p role='alert' className='text-destructive text-sm'>
          {status.error.message}
        </p>
      ) : status.data?.enabled ? (
        <SignUpForm initialInviteCode={search.invite || ''} />
      ) : (
        <p className='text-muted-foreground text-sm leading-relaxed'>{t('registration.closed')}</p>
      )}
    </EditorialAuthShell>
  );
}
