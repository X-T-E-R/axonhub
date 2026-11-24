import { createFileRoute, redirect } from '@tanstack/react-router';
import SignIn from '@/features/auth/sign-in';
import { getTokenFromStorage } from '@/stores/authStore';

export const Route = createFileRoute('/(auth)/sign-in')({
  validateSearch: (search: Record<string, unknown>): { email?: string; redirect?: string } => ({
    email: typeof search.email === 'string' ? search.email.trim() || undefined : undefined,
    redirect: typeof search.redirect === 'string' ? search.redirect : undefined,
  }),
  beforeLoad: () => {
    if (getTokenFromStorage()) {
      throw redirect({ to: '/' });
    }
  },
  component: SignIn,
});
