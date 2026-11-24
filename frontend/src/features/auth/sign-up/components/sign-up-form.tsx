import { useEffect, type HTMLAttributes } from 'react';
import { z } from 'zod';
import { useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { useMutation } from '@tanstack/react-query';
import { useNavigate } from '@tanstack/react-router';
import { ShieldAlert } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { authApi } from '@/lib/api-client';
import { cn } from '@/lib/utils';
import { passwordSchema } from '@/lib/validation';
import { Button } from '@/components/ui/button';
import { Form, FormControl, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { PasswordInput } from '@/components/password-input';
import { useSignIn } from '../../data/auth';

interface SignUpFormProps extends HTMLAttributes<HTMLFormElement> {
  initialInviteCode?: string;
}

export function SignUpForm({ className, initialInviteCode = '', ...props }: SignUpFormProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();

  const schema = z
    .object({
      firstName: z.string().trim().min(1, t('users.validation.firstNameRequired')).max(128),
      lastName: z.string().trim().min(1, t('users.validation.lastNameRequired')).max(128),
      email: z.email().max(254),
      password: passwordSchema(t).refine((value) => new TextEncoder().encode(value).length <= 72, t('registration.passwordTooLong')),
      confirmPassword: z.string(),
      inviteCode: z
        .string()
        .trim()
        .min(1, t('registration.inviteRequired'))
        .refine((v) => /^[A-Za-z0-9._-]{4,128}$/.test(v), t('registration.inviteInvalidFormat')),
    })
    .refine((data) => data.password === data.confirmPassword, {
      message: t('users.validation.passwordsNotMatch'),
      path: ['confirmPassword'],
    });

  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: {
      firstName: '',
      lastName: '',
      email: '',
      password: '',
      confirmPassword: '',
      inviteCode: initialInviteCode,
    },
  });

  useEffect(() => {
    if (initialInviteCode && !form.getValues('inviteCode')) {
      form.setValue('inviteCode', initialInviteCode);
    }
  }, [initialInviteCode, form]);

  const signIn = useSignIn();
  const register = useMutation({
    mutationFn: (data: z.infer<typeof schema>) => authApi.signUp(data),
    onSuccess: async (_, data) => {
      try {
        await signIn.mutateAsync({ email: data.email, password: data.password });
      } catch {
        toast.success(t('registration.signUpCreatedSignIn'));
        void navigate({ to: '/sign-in', search: { email: data.email } });
      }
    },
  });

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit((data) => register.mutate(data))} className={cn('grid gap-4', className)} {...props}>
        <div className='grid grid-cols-2 gap-3'>
          {(['lastName', 'firstName'] as const).map((name) => (
            <FormField
              key={name}
              control={form.control}
              name={name}
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t(`portal.${name}`)}</FormLabel>
                  <FormControl>
                    <Input autoComplete={name === 'firstName' ? 'given-name' : 'family-name'} className='bg-background h-10' {...field} />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          ))}
        </div>

        <FormField
          control={form.control}
          name='email'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('auth.signIn.form.email.label')}</FormLabel>
              <FormControl>
                <Input type='email' autoComplete='email' className='bg-background h-10' placeholder='name@zju.edu.cn' {...field} />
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
                <PasswordInput autoComplete='new-password' className='bg-background h-10' {...field} />
              </FormControl>
              <p
                data-testid='signup-password-safety-note'
                className='text-muted-foreground flex items-start gap-1.5 pt-0.5 text-xs leading-relaxed'
              >
                <ShieldAlert className='text-primary mt-0.5 size-3.5 shrink-0' aria-hidden='true' />
                <span>{t('registration.passwordSafetyReminder')}</span>
              </p>
              <FormMessage />
            </FormItem>
          )}
        />

        <FormField
          control={form.control}
          name='confirmPassword'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('users.form.confirmPassword')}</FormLabel>
              <FormControl>
                <PasswordInput autoComplete='new-password' className='bg-background h-10' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        <FormField
          control={form.control}
          name='inviteCode'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('registration.inviteCode')}</FormLabel>
              <FormControl>
                <Input
                  autoComplete='off'
                  spellCheck={false}
                  placeholder={t('registration.invitePlaceholder')}
                  className='bg-background h-10 font-mono text-sm'
                  {...field}
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        {register.error && (
          <p role='alert' className='text-destructive text-sm'>
            {register.error.message}
          </p>
        )}

        <Button type='submit' className='mt-1 h-11 w-full font-medium' disabled={register.isPending || signIn.isPending}>
          {register.isPending || signIn.isPending ? t('common.buttons.processing') : t('registration.signUp')}
        </Button>
      </form>
    </Form>
  );
}
