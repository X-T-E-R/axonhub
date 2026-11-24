import { useEffect, useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Skeleton } from '@/components/ui/skeleton';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import {
  DOCUMENT_FIELDS,
  MODEL_SERIES_FIELDS,
  ONBOARDING_FIELDS,
  type PortalContent,
} from '@/features/portal/data';
import { PortalError } from '@/features/portal/layout';
import { KikiTelemetryPanel } from './kiki-telemetry-panel';
import { PortalDocumentsEditor } from './portal-documents-editor';
import { PortalModelSeriesEditor } from './portal-model-series-editor';
import { PortalOnboardingEditor } from './portal-onboarding-editor';

const ADMIN_PORTAL_SETTINGS_QUERY = `
  query AdminPortalSettings {
    portalSettings {
      announcements { ${DOCUMENT_FIELDS} }
      guides { ${DOCUMENT_FIELDS} }
      modelSeries { ${MODEL_SERIES_FIELDS} }
      autoIncludeUnmatchedModels
      onboarding { ${ONBOARDING_FIELDS} }
    }
  }
`;

const UPDATE_PORTAL_SETTINGS_MUTATION = `
  mutation SaveAdminPortalSettings($input: PortalSettingsInput!) {
    updatePortalSettings(input: $input) {
      announcements { ${DOCUMENT_FIELDS} }
      guides { ${DOCUMENT_FIELDS} }
      modelSeries { ${MODEL_SERIES_FIELDS} }
      autoIncludeUnmatchedModels
      onboarding { ${ONBOARDING_FIELDS} }
    }
  }
`;

const EMPTY_DRAFT: PortalContent = {
  announcements: [],
  guides: [],
  modelSeries: [],
  autoIncludeUnmatchedModels: true,
  onboarding: {
    heroTitle: '',
    heroSubtitle: '',
    downloads: [],
    quickstartSteps: [],
    wechatSteps: [],
    skillsHint: '',
  },
};

export function PortalSettings() {
  const { t } = useTranslation();
  const [section, setSection] = useState<'onboarding' | 'series' | 'documents' | 'telemetry'>('onboarding');
  const [draft, setDraft] = useState<PortalContent>(EMPTY_DRAFT);

  const query = useQuery({
    queryKey: ['portal-settings'],
    queryFn: () => graphqlRequest<{ portalSettings: PortalContent }>(ADMIN_PORTAL_SETTINGS_QUERY),
  });

  useEffect(() => {
    if (query.data?.portalSettings) {
      setDraft(query.data.portalSettings);
    }
  }, [query.data]);

  const save = useMutation({
    mutationFn: () =>
      graphqlRequest<{ updatePortalSettings: PortalContent }>(UPDATE_PORTAL_SETTINGS_MUTATION, {
        input: {
          announcements: draft.announcements,
          guides: draft.guides,
          modelSeries: draft.modelSeries,
          autoIncludeUnmatchedModels: draft.autoIncludeUnmatchedModels,
          onboarding: draft.onboarding,
        },
      }),
    onSuccess: (res) => {
      if (res?.updatePortalSettings) {
        setDraft(res.updatePortalSettings);
      }
      toast.success(t('portal.saved'));
      void query.refetch();
    },
    onError: (err: Error) => {
      toast.error(err.message || t('common.errors.systemUpdateFailed'));
    },
  });

  if (query.error) return <PortalError error={query.error} retry={() => void query.refetch()} />;
  if (query.isLoading) return <Skeleton className='h-96 w-full' />;

  return (
    <div className='space-y-5'>
      <div className='flex flex-wrap items-center justify-between gap-3'>
        <div className='space-y-0.5'>
          <h2 className='text-foreground text-base font-semibold'>{t('portal.portalSettings')}</h2>
          <p className='text-muted-foreground text-xs'>{t('portal.admin.portalSettingsSubtitle')}</p>
        </div>
        {section !== 'telemetry' && (
          <Button type='button' disabled={save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? t('common.buttons.saving') : t('portal.save')}
          </Button>
        )}
      </div>

      {save.error && (
        <p role='alert' className='text-destructive text-sm'>
          {save.error.message}
        </p>
      )}

      <Tabs value={section} onValueChange={(v) => setSection(v as typeof section)} className='space-y-4'>
        <TabsList className='flex w-full flex-wrap justify-start gap-1'>
          <TabsTrigger value='onboarding'>{t('portal.admin.tabOnboarding')}</TabsTrigger>
          <TabsTrigger value='series'>
            {t('portal.admin.tabModelSeries')} ({draft.modelSeries.length})
          </TabsTrigger>
          <TabsTrigger value='documents'>
            {t('portal.admin.tabDocuments')} ({draft.announcements.length + draft.guides.length})
          </TabsTrigger>
          <TabsTrigger value='telemetry'>{t('portal.admin.tabTelemetry')}</TabsTrigger>
        </TabsList>

        <TabsContent value='onboarding' className='mt-0'>
          <PortalOnboardingEditor
            onboarding={draft.onboarding}
            onChange={(onboarding) => setDraft((old) => ({ ...old, onboarding }))}
          />
        </TabsContent>

        <TabsContent value='series' className='mt-0'>
          <PortalModelSeriesEditor
            series={draft.modelSeries}
            autoIncludeUnmatchedModels={draft.autoIncludeUnmatchedModels}
            onChangeSeries={(modelSeries) => setDraft((old) => ({ ...old, modelSeries }))}
            onChangeAutoInclude={(autoIncludeUnmatchedModels) => setDraft((old) => ({ ...old, autoIncludeUnmatchedModels }))}
          />
        </TabsContent>

        <TabsContent value='documents' className='mt-0'>
          <PortalDocumentsEditor
            announcements={draft.announcements}
            guides={draft.guides}
            onChange={(category, docs) => setDraft((old) => ({ ...old, [category]: docs }))}
          />
        </TabsContent>

        <TabsContent value='telemetry' className='mt-0'>
          <KikiTelemetryPanel />
        </TabsContent>
      </Tabs>
    </div>
  );
}
