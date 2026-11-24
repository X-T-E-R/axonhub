import { Link, useSearch } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { EditorialAuthShell } from '../components/editorial-auth-shell';
import { useSystemStatus } from '../data/initialization';
import { useRegistrationStatus } from '../data/registration';
import { UserAuthForm } from './components/user-auth-form';

export default function SignIn() {
  const { t } = useTranslation();
  const search = useSearch({ strict: false }) as { email?: string };
  const registration = useRegistrationStatus();
  const { data: systemStatus } = useSystemStatus();
  const brandName = systemStatus?.brandName?.trim();
  const title = brandName ? t('auth.signIn.titleWithBrand', { brand: brandName }) : t('auth.signIn.title');

  return (
    <EditorialAuthShell
      title={title}
      subtitle={t('auth.signIn.subtitle')}
      footer={
        registration.data?.enabled ? (
          <p className='text-muted-foreground'>
            {t('registration.needInviteAccount')}{' '}
            <Link to='/sign-up' className='text-primary font-medium underline-offset-4 hover:underline'>
              {t('registration.signUp')}
            </Link>
          </p>
        ) : undefined
      }
    >
      <UserAuthForm initialEmail={search.email || ''} />
    </EditorialAuthShell>
  );
}
