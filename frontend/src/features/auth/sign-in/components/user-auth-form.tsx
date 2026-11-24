import { HTMLAttributes, useEffect } from 'react';
import { z } from 'zod';
import { useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { LogIn } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { passwordSchema } from '@/lib/validation';
import { Button } from '@/components/ui/button';
import { Form, FormControl, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { PasswordInput } from '@/components/password-input';
import { useSignIn, useOIDCProviders, useOIDCAuthorize } from '@/features/auth/data/auth';

interface UserAuthFormProps extends HTMLAttributes<HTMLFormElement> {
  initialEmail?: string;
}

const createFormSchema = (t: (key: string) => string) =>
  z.object({
    email: z.email().min(1, { message: t('auth.signIn.validation.emailRequired') }),
    password: passwordSchema(t),
  });

export function UserAuthForm({ className, initialEmail = '', ...props }: UserAuthFormProps) {
  const { t } = useTranslation();
  const signInMutation = useSignIn();
  const { data: oidcProviders } = useOIDCProviders();
  const oidcAuthorizeMutation = useOIDCAuthorize();

  const formSchema = createFormSchema(t);
  const form = useForm<z.infer<typeof formSchema>>({
    resolver: zodResolver(formSchema),
    defaultValues: {
      email: initialEmail,
      password: '',
    },
  });

  useEffect(() => {
    if (initialEmail && !form.getValues('email')) {
      form.setValue('email', initialEmail);
    }
  }, [initialEmail, form]);

  function onSubmit(data: z.infer<typeof formSchema>) {
    signInMutation.mutate(data);
  }

  const isPasswordLoginDisabled = oidcProviders?.some((p) => p.active && p.oidc_login_only);

  return (
    <Form {...form}>
      {!isPasswordLoginDisabled && (
        <form onSubmit={form.handleSubmit(onSubmit)} className={cn('grid gap-4', className)} {...props}>
          <FormField
            control={form.control}
            name='email'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('auth.signIn.form.email.label')}</FormLabel>
                <FormControl>
                  <Input
                    type='email'
                    autoComplete='email'
                    placeholder={t('auth.signIn.form.email.placeholder')}
                    className='bg-background h-10'
                    data-testid='sign-in-email'
                    {...field}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='password'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('auth.signIn.form.password.label')}</FormLabel>
                <FormControl>
                  <PasswordInput
                    autoComplete='current-password'
                    placeholder={t('auth.signIn.form.password.placeholder')}
                    className='bg-background h-10'
                    data-testid='sign-in-password'
                    {...field}
                  />
                </FormControl>
                <p className='text-muted-foreground pt-0.5 text-xs leading-relaxed'>{t('auth.signIn.forgotPasswordAdminHint')}</p>
                <FormMessage />
              </FormItem>
            )}
          />

          <Button type='submit' className='mt-2 h-11 w-full font-medium' disabled={signInMutation.isPending} data-testid='sign-in-submit'>
            {signInMutation.isPending ? t('auth.signIn.form.signingIn') : t('auth.signIn.form.signInButton')}
          </Button>
        </form>
      )}

      {oidcProviders && oidcProviders.length > 0 && (
        <div className={cn(!isPasswordLoginDisabled && 'mt-5')}>
          {!isPasswordLoginDisabled && (
            <div className='relative my-4'>
              <div className='absolute inset-0 flex items-center'>
                <span className='border-border w-full border-t' />
              </div>
              <div className='relative flex justify-center text-xs'>
                <span className='bg-card text-muted-foreground px-2'>{t('auth.signIn.orContinueWith')}</span>
              </div>
            </div>
          )}

          <div className='grid gap-2'>
            {oidcProviders.map((provider) => {
              const isInactive = provider.active === false;
              const providerId = provider.id || provider.name;
              const providerLabel = provider.display_name || provider.name;

              return (
                <Button
                  key={providerId}
                  type='button'
                  variant='outline'
                  className={cn('h-11 w-full', isInactive && 'border-destructive border-2')}
                  disabled={oidcAuthorizeMutation.isPending}
                  onClick={() => oidcAuthorizeMutation.mutate(providerId)}
                >
                  {provider.icon_url ? (
                    <img src={provider.icon_url} alt='' className='mr-2 size-4 object-contain' />
                  ) : (
                    <LogIn className='mr-2 size-4' aria-hidden='true' />
                  )}
                  <span className='truncate'>{providerLabel}</span>
                </Button>
              );
            })}
          </div>
        </div>
      )}
    </Form>
  );
}
