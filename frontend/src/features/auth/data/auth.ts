import { useEffect } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { useRouter, useRouterState } from '@tanstack/react-router';
import { graphqlRequest } from '@/gql/graphql';
import { ME_QUERY } from '@/gql/users';
import { toast } from 'sonner';
import { useAuthStore, setTokenToStorage, removeTokenFromStorage } from '@/stores/authStore';
import { AuthUser } from '@/stores/authStore';
import { authApi } from '@/lib/api-client';
import i18n from '@/lib/i18n';
import { portalRequest, IDENTITY_QUERY, type PortalIdentity } from '@/features/portal/data';
import { userLandingPath } from '@/features/portal/entry';

export interface SignInInput {
  email: string;
  password: string;
}

interface MeResponse {
  me: AuthUser;
}

export function normalizeCachedUserID(raw: unknown): string {
  if (typeof raw === 'string') return raw;
  if (typeof raw === 'number' && Number.isFinite(raw)) return String(raw);
  if (raw && typeof raw === 'object' && 'id' in raw) {
    const inner = (raw as { id?: unknown }).id;
    if (typeof inner === 'string' || typeof inner === 'number') return String(inner);
  }
  return '';
}

export function matchesCachedPortalIdentity(
  cached: AuthUser | null,
  me: Pick<PortalIdentity, 'id' | 'email'>
): boolean {
  if (!cached) return false;
  const numericID = String(me.id);
  const cachedID = normalizeCachedUserID(cached.id);
  if (cachedID === numericID || cachedID.endsWith(`/${numericID}`)) return true;
  if (cached.email && me.email && cached.email.toLowerCase() === me.email.toLowerCase()) return true;
  return false;
}

export function useMe(enabled = true) {
  const { setUser, accessToken } = useAuthStore((state) => state.auth);
  const isPortalRoute = useRouterState({ select: (s) => s.location.pathname.startsWith('/portal') });

  const query = useQuery({
    queryKey: ['me', accessToken, isPortalRoute],
    queryFn: async (): Promise<AuthUser> => {
      const { me } = await portalRequest<{ me: PortalIdentity }>(IDENTITY_QUERY);
      if (me.accessMode === 'portal') {
        return { ...me, id: String(me.id), isOwner: false, scopes: [], roles: [], projects: [] };
      }
      // On /portal/* routes, preserve cached legacy/owner privileges (matching numeric IDs,
      // Relay global IDs like `gid://axonhub/User/1`, and `/admin/auth/signin` GUID objects)
      // and safely hydrate from /admin/graphql if privileges are missing.
      if (isPortalRoute) {
        const cached = useAuthStore.getState().auth.user;
        const resolvedID = normalizeCachedUserID(cached?.id) || String(me.id);
        if (matchesCachedPortalIdentity(cached, me) && cached && (cached.isOwner || (cached.scopes?.length ?? 0) > 0)) {
          return { ...cached, ...me, id: resolvedID };
        }
        try {
          const data = await graphqlRequest<MeResponse>(ME_QUERY);
          return { ...data.me, cohort: me.cohort };
        } catch {
          if (matchesCachedPortalIdentity(cached, me) && cached) {
            return { ...cached, ...me, id: resolvedID };
          }
          return { ...me, id: String(me.id), isOwner: false, scopes: [], roles: [], projects: [] };
        }
      }
      const data = await graphqlRequest<MeResponse>(ME_QUERY);
      return { ...data.me, cohort: me.cohort };
    },
    enabled: enabled && !!accessToken,
    staleTime: 30_000,
    retry: false,
  });

  // Update auth store when data changes
  useEffect(() => {
    if (query.data) {
      setUser(query.data);

      // Sync account preferLanguage only when the browser has no explicit language choice yet
      const storedLang = (() => {
        try {
          return localStorage.getItem('i18nextLng');
        } catch {
          return null;
        }
      })();
      const rawLang = query.data.preferLanguage?.trim();
      if (!storedLang && rawLang) {
        const normalized = rawLang.toLowerCase().startsWith('zh') ? 'zh' : rawLang;
        if (normalized !== i18n.language) {
          i18n.changeLanguage(normalized);
        }
      }
    }
  }, [query.data, setUser]);

  return query;
}

export function useSignIn() {
  const { setUser, setAccessToken } = useAuthStore((state) => state.auth);
  const router = useRouter();

  return useMutation({
    mutationFn: async (input: SignInInput) => {
      return await authApi.signIn(input);
    },
    onSuccess: (data) => {
      // Store token in localStorage
      setTokenToStorage(data.token);

      const rawLang = data.user.preferLanguage?.trim();

      // Update auth store
      setAccessToken(data.token);
      setUser(data.user);

      // Only override active i18n language when user explicitly saved one
      if (rawLang) {
        const normalized = rawLang.toLowerCase().startsWith('zh') ? 'zh' : rawLang;
        if (normalized !== i18n.language) {
          i18n.changeLanguage(normalized);
        }
      }

      toast.success(i18n.t('common.success.signedIn'));

      // Redirect based on user role
      // Owner users go to dashboard, non-owner users go to requests page
      const redirectPath = userLandingPath(data.user);
      router.navigate({ to: redirectPath });
    },
    onError: (error: any) => {
      const errorMessage = error.message || 'Failed to sign in';
      toast.error(errorMessage);
    },
  });
}

export function useSignOut() {
  const { reset } = useAuthStore((state) => state.auth);
  const router = useRouter();

  return () => {
    // Clear token from localStorage
    removeTokenFromStorage();

    // Clear auth store
    reset();

    toast.success(i18n.t('common.success.signedOut'));

    // Redirect to sign in page
    router.navigate({ to: '/sign-in' });
  };
}

export function useOIDCProviders() {
  return useQuery({
    queryKey: ['oidc-providers'],
    queryFn: async () => {
      const response = await authApi.getOIDCProviders();
      return response.data || [];
    },
    staleTime: 5 * 60 * 1000, // 5 minutes
    retry: 1,
  });
}

export function useOIDCAuthorize() {
  return useMutation({
    mutationFn: async (providerId: string) => {
      return await authApi.getOIDCAuthorizeURL(providerId);
    },
    onSuccess: (response) => {
      if (response && response.data && response.data.url) {
        window.location.href = response.data.url;
      } else {
        toast.error('Invalid authorization URL received');
      }
    },
    onError: (error: unknown) => {
      const errorMessage = error instanceof Error ? error.message : 'Failed to initialize SSO login';
      toast.error(errorMessage);
    },
  });
}

export function useOIDCExchange() {
  const { setUser, setAccessToken } = useAuthStore((state) => state.auth);
  const router = useRouter();

  return useMutation({
    mutationFn: async (code: string) => {
      return await authApi.exchangeOIDCCode(code);
    },
    onSuccess: (response) => {
      const data = response.data;

      // Store token in localStorage
      setTokenToStorage(data.token);

      const rawLang = data.user.preferLanguage?.trim();

      // Update auth store
      setAccessToken(data.token);
      setUser(data.user);

      // Only override active i18n language when user explicitly saved one
      if (rawLang) {
        const normalized = rawLang.toLowerCase().startsWith('zh') ? 'zh' : rawLang;
        if (normalized !== i18n.language) {
          i18n.changeLanguage(normalized);
        }
      }

      toast.success(i18n.t('common.success.signedIn'));

      // Redirect based on user role
      const redirectPath = userLandingPath(data.user);
      router.navigate({ to: redirectPath });
    },
    onError: (error: unknown) => {
      const errorMessage = error instanceof Error ? error.message : 'SSO login failed';
      toast.error(errorMessage);
      router.navigate({ to: '/sign-in' });
    },
  });
}
