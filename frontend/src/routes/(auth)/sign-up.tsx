import { createFileRoute } from '@tanstack/react-router';
import SignUp from '@/features/auth/sign-up';

export const Route = createFileRoute('/(auth)/sign-up')({
  validateSearch: (search: Record<string, unknown>): { invite?: string } => {
    const raw = typeof search.invite === 'string' ? search.invite : typeof search.code === 'string' ? search.code : undefined;
    return { invite: raw?.trim() || undefined };
  },
  component: SignUp,
});
