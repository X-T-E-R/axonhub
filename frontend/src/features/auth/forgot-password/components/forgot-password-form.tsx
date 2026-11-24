import { Link } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';

export function ForgotPasswordForm() {
  const { t } = useTranslation();

  return (
    <div className='space-y-4'>
      <p className='text-muted-foreground text-sm leading-relaxed'>{t('auth.signIn.forgotPasswordDetail')}</p>
      <Button asChild className='h-11 w-full'>
        <Link to='/sign-in'>{t('registration.signIn')}</Link>
      </Button>
    </div>
  );
}
