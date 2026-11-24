import { useMutation, useQueryClient } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { UPDATE_ME_MUTATION } from '@/gql/users';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { useAuthStore } from '@/stores/authStore';
import { portalRequest } from '@/features/portal/data';

const UPDATE_PORTAL_LANGUAGE_MUTATION = `mutation UpdatePortalLanguage($preferLanguage: String) {
  updateProfile(preferLanguage: $preferLanguage) {
    id
  }
}`;

function normalizeLanguageCode(lang?: string | null): 'zh' | 'en' {
  if (!lang) return 'zh';
  return lang.toLowerCase().startsWith('en') ? 'en' : 'zh';
}

export function useLanguage() {
  const { i18n, t } = useTranslation();
  const auth = useAuthStore((state) => state.auth);
  const queryClient = useQueryClient();

  const updateLanguageMutation = useMutation({
    mutationFn: async (language: string) => {
      if (!auth.user) {
        throw new Error('User not authenticated');
      }
      const isPortalContext =
        auth.user.accessMode === 'portal' ||
        (typeof window !== 'undefined' && window.location.pathname.startsWith('/portal'));

      if (isPortalContext) {
        await portalRequest(UPDATE_PORTAL_LANGUAGE_MUTATION, { preferLanguage: language });
        return { preferLanguage: language };
      }

      const response = (await graphqlRequest(UPDATE_ME_MUTATION, {
        input: {
          preferLanguage: language,
        },
      })) as { updateMe: { preferLanguage?: string } };
      return { preferLanguage: response.updateMe?.preferLanguage || language };
    },
    onSuccess: (updatedUser, requestedLanguage) => {
      const nextLang = normalizeLanguageCode(updatedUser.preferLanguage || requestedLanguage);
      if (auth.user) {
        auth.setUser({
          ...auth.user,
          preferLanguage: nextLang,
        });
      }
      void queryClient.invalidateQueries({ queryKey: ['me'] });
      const languageName = nextLang === 'en' ? 'English' : '中文';
      toast.success(t('language.changeSuccess', { language: languageName }));
    },
    onError: (error: Error) => {
      toast.error(t('language.changeError', { error: error.message }));
      if (auth.user?.preferLanguage) {
        void i18n.changeLanguage(normalizeLanguageCode(auth.user.preferLanguage));
      }
    },
  });

  const changeLanguage = async (language: string) => {
    const normalized = normalizeLanguageCode(language);
    try {
      await i18n.changeLanguage(normalized);

      if (auth.user && auth.accessToken) {
        updateLanguageMutation.mutate(normalized);
      } else {
        const languageName = normalized === 'en' ? 'English' : '中文';
        toast.success(t('language.changeSuccess', { language: languageName }));
      }
    } catch (error) {
      toast.error(t('language.changeError', { error: String(error) }));
    }
  };

  const initializeLanguage = (userLanguage?: string) => {
    const normalized = normalizeLanguageCode(userLanguage);
    if (userLanguage && normalized !== normalizeLanguageCode(i18n.language)) {
      void i18n.changeLanguage(normalized);
    }
  };

  return {
    currentLanguage: normalizeLanguageCode(i18n.language),
    changeLanguage,
    initializeLanguage,
    isUpdating: updateLanguageMutation.isPending,
  };
}
