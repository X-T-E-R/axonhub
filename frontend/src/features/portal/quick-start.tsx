import { useEffect, useMemo, useRef, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { ArrowUpRight, ShieldAlert } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Label } from '@/components/ui/label';
import { CodeBlock } from '@/components/ai-elements/code-block';
import { cn } from '@/lib/utils';
import {
  type PortalKey,
  type PortalModel,
  type PortalModelChannel,
  portalRequest,
  MODELS_QUERY,
  MODEL_CHANNELS_QUERY,
  usePortalQuery,
} from './data';
import { usePortalGroup } from './layout';
import {
  deriveModelAccessPolicy,
  formatApiFormatLabels,
  modelSupportsSurface,
  resolveGatewayDataOrigin,
  type PortalHarnessSurface,
} from './portal-helpers';
import { ModelSurfaceChips } from './pool-quota-ledger';
import { accessTemplates } from './templates';

type QuickStartScopeFilter = 'all' | Exclude<PortalHarnessSurface, 'kiki'>;

export function QuickStart({ keys, initialModel, channelID }: { keys: PortalKey[]; initialModel?: PortalModel; channelID?: string }) {
  const { t } = useTranslation();
  const group = usePortalGroup();
  const enabledKeys = keys.filter((k) => k.status === 'enabled');
  const [keyID, setKeyID] = useState<number | null>(enabledKeys[0]?.id ?? null);
  const [scopeFilter, setScopeFilter] = useState<QuickStartScopeFilter>('all');
  const models = usePortalQuery<{ models: PortalModel[] }>(
    'key-models',
    MODELS_QUERY,
    { projectID: group?.id, keyID },
    !!group?.member && !channelID
  );
  const channels = usePortalQuery<{ modelChannels: PortalModelChannel[] }>(
    'key-model-channels',
    MODEL_CHANNELS_QUERY,
    { projectID: group?.id, keyID },
    !!group?.member && !!channelID
  );
  const rawAvailableModels = channelID
    ? channels.data?.modelChannels.find((channel) => channel.id === channelID)?.models
    : models.data?.models;

  const availableModels = useMemo(() => {
    const list = rawAvailableModels ?? [];
    if (scopeFilter === 'all') return list;
    return list.filter((m) => {
      const policy = deriveModelAccessPolicy(m.id, m.apiFormats, m.type);
      return modelSupportsSurface(policy, scopeFilter);
    });
  }, [rawAvailableModels, scopeFilter]);

  const [modelID, setModelID] = useState(initialModel?.id || '');
  const [templateID, setTemplateID] = useState('');
  const [revealing, setRevealing] = useState(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  useEffect(() => {
    if (!enabledKeys.some((k) => k.id === keyID)) setKeyID(enabledKeys[0]?.id ?? null);
  }, [keys, keyID]);

  const model = availableModels.find((m) => m.id === modelID) || availableModels[0];
  const policy = model ? deriveModelAccessPolicy(model.id, model.apiFormats, model.type) : null;
  const liveFormatLabels = model ? formatApiFormatLabels(model.apiFormats, model.type) : [];
  const templates = model ? accessTemplates(model) : [];
  const preferredDefaultTemplateID =
    scopeFilter === 'api' ? 'translate-config' : scopeFilter === 'other_harness' ? 'claude-code-dsh' : '';
  const template =
    templates.find((tpl) => tpl.id === templateID) ||
    (preferredDefaultTemplateID ? templates.find((tpl) => tpl.id === preferredDefaultTemplateID) : undefined) ||
    templates[0];
  const selectedKey = enabledKeys.find((k) => k.id === keyID);
  const base = resolveGatewayDataOrigin(window.location.origin);
  const fallbackOtherHarnessModel = useMemo(
    () =>
      (rawAvailableModels ?? []).find((m) => m.id === 'swe-2.1') ||
      (rawAvailableModels ?? []).find((m) => m.id === 'deepseek-v4.1-flash'),
    [rawAvailableModels]
  );

  async function copyCode() {
    if (!selectedKey) {
      toast.error(t('portal.noKeysHelp'));
      return;
    }
    setRevealing(true);
    try {
      const { revealKey } = await portalRequest<{ revealKey: string }>('mutation Reveal($id: Int!) { revealKey(id: $id) }', {
        id: selectedKey.id,
      });
      if (!mounted.current || !template || !model) return;
      await navigator.clipboard.writeText(template.code(base, model.id, revealKey));
      toast.success(t('portal.copied'));
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t('portal.copyFailed'));
    } finally {
      if (mounted.current) setRevealing(false);
    }
  }

  return (
    <Card className='border-border/75 bg-card min-w-0 rounded-xl shadow-none' data-testid='portal-quick-start'>
      <CardHeader className='flex flex-col gap-3 pb-4 sm:flex-row sm:items-center sm:justify-between'>
        <CardTitle className='text-base font-semibold'>{t('portal.quickStart')}</CardTitle>
        <div
          role='tablist'
          aria-label={t('portal.accessBoundaryLabel')}
          data-testid='quickstart-scope-filter'
          className='bg-secondary/80 inline-flex flex-wrap items-center gap-1 rounded-lg p-1'
        >
          {(
            [
              { id: 'all', labelKey: 'portal.filterScopeAll' },
              { id: 'codex', labelKey: 'portal.filterScopeCodex' },
              { id: 'other_harness', labelKey: 'portal.filterScopeOtherHarness' },
              { id: 'api', labelKey: 'portal.filterScopeApi' },
            ] as const
          ).map((tab) => {
            const active = scopeFilter === tab.id;
            return (
              <button
                key={tab.id}
                type='button'
                role='tab'
                aria-selected={active}
                data-testid={`quickstart-scope-${tab.id}`}
                onClick={() => {
                  setScopeFilter(tab.id);
                  setModelID('');
                  setTemplateID('');
                }}
                className={cn(
                  'min-h-8 rounded-md px-2.5 text-xs font-medium transition-colors',
                  active ? 'bg-background text-foreground shadow-2xs' : 'text-muted-foreground hover:text-foreground'
                )}
              >
                {t(tab.labelKey)}
              </button>
            );
          })}
        </div>
      </CardHeader>

      <CardContent className='space-y-5'>
        <div className='grid min-w-0 gap-6 md:grid-cols-[minmax(220px,1fr)_minmax(0,2fr)]'>
          <div className='space-y-4'>
            <div className='space-y-2'>
              <Label htmlFor='quick-key'>{t('portal.key')}</Label>
              <select
                id='quick-key'
                className='bg-background border-border h-10 w-full rounded-md border px-2.5 text-sm'
                value={keyID ?? ''}
                onChange={(e) => {
                  setKeyID(Number(e.target.value));
                  setModelID('');
                  setTemplateID('');
                }}
              >
                <option value='' disabled>
                  {t('portal.noKeys')}
                </option>
                {enabledKeys.map((k) => (
                  <option key={k.id} value={k.id}>
                    {k.name}
                  </option>
                ))}
              </select>
            </div>
            {!enabledKeys.length && (
              <Button asChild size='sm'>
                <Link to='/portal/keys'>{t('portal.createKey')}</Link>
              </Button>
            )}

            <div className='space-y-2'>
              <Label htmlFor='quick-model'>{t('portal.model')}</Label>
              <select
                id='quick-model'
                data-testid='quickstart-model-select'
                className='bg-background border-border h-10 w-full rounded-md border px-2.5 text-sm'
                value={model?.id || ''}
                onChange={(e) => {
                  setModelID(e.target.value);
                  setTemplateID('');
                }}
              >
                <option value='' disabled>
                  {t('portal.noModels')}
                </option>
                {availableModels.map((m) => {
                  const p = deriveModelAccessPolicy(m.id, m.apiFormats, m.type);
                  return (
                    <option key={m.id} value={m.id}>
                      {m.id} · {t(p.shortLabelKey)}
                    </option>
                  );
                })}
              </select>

              {policy && (
                <div className='flex flex-wrap items-center gap-1.5 pt-1' data-testid='quickstart-model-policy'>
                  {liveFormatLabels.map((fmt) => (
                    <span
                      key={fmt}
                      className='border-border/80 bg-background text-muted-foreground rounded border px-2 py-0.5 font-mono text-[11px]'
                    >
                      {fmt}
                    </span>
                  ))}
                  <ModelSurfaceChips policy={policy} />
                </div>
              )}
            </div>

            <div>
              <Label>{t('portal.baseURL')}</Label>
              <p className='text-muted-foreground mt-1.5 font-mono text-xs break-all'>{base}</p>
            </div>
          </div>

          <div className='min-w-0 space-y-3'>
            {policy?.accessTier === 'kiki_only' ? (
              <div
                data-testid='quickstart-kiki-only-notice'
                className='border-amber-700/25 bg-amber-500/5 space-y-3 rounded-lg border p-4 sm:p-5'
              >
                <div className='flex items-start gap-2.5'>
                  <ShieldAlert className='mt-0.5 size-4 shrink-0 text-amber-700 dark:text-amber-400' aria-hidden='true' />
                  <div className='space-y-1.5'>
                    <h3 className='text-foreground text-sm font-semibold'>{t('portal.kikiOnlyBlockTitle')}</h3>
                    <p className='text-muted-foreground max-w-[40ic] text-xs leading-relaxed sm:text-sm'>
                      {t('portal.kikiOnlyBlockDesc')}
                    </p>
                  </div>
                </div>
                <div className='flex flex-wrap items-center gap-2.5 pt-1'>
                  <Button asChild size='sm'>
                    <Link to='/portal'>{t('portal.goToKikiSetup')}</Link>
                  </Button>
                  {fallbackOtherHarnessModel && (
                    <Button
                      type='button'
                      size='sm'
                      variant='outline'
                      data-testid='quickstart-switch-other-harness'
                      onClick={() => {
                        setModelID(fallbackOtherHarnessModel.id);
                        setTemplateID('claude-code-dsh');
                      }}
                    >
                      {t('portal.switchToOtherHarnessModel', { model: fallbackOtherHarnessModel.id })}
                    </Button>
                  )}
                  <Link
                    to='/portal/guides'
                    search={{ doc: 'why-kiki-and-rules' }}
                    className='text-primary inline-flex items-center gap-1 text-xs font-medium underline-offset-4 hover:underline'
                  >
                    <span>{t('portal.viewExternalSafetyGuide')}</span>
                    <ArrowUpRight className='size-3.5' aria-hidden='true' />
                  </Link>
                </div>
              </div>
            ) : templates.length > 0 ? (
              <>
                <div className='flex flex-wrap items-center gap-2'>
                  <Label htmlFor='quick-protocol' className='sr-only'>
                    {t('portal.protocol')}
                  </Label>
                  <select
                    id='quick-protocol'
                    value={template?.id}
                    onChange={(e) => setTemplateID(e.target.value)}
                    className='bg-background border-border h-9 rounded-md border px-2.5 text-sm'
                  >
                    {templates.map((tpl) => (
                      <option key={tpl.id} value={tpl.id}>
                        {tpl.label}
                      </option>
                    ))}
                  </select>
                  <Button
                    type='button'
                    size='sm'
                    variant='outline'
                    className='h-9'
                    disabled={!selectedKey || revealing}
                    onClick={() => void copyCode()}
                  >
                    {t('portal.copyCode')}
                  </Button>
                  {template?.id === 'codex' ? (
                    <Link
                      to='/portal/guides'
                      search={{ doc: 'codex-quickstart' }}
                      className='text-primary ml-auto inline-flex items-center gap-1 text-xs font-medium underline-offset-4 hover:underline'
                    >
                      <span>{t('portal.codex.readFullGuide')}</span>
                      <ArrowUpRight className='size-3.5' aria-hidden='true' />
                    </Link>
                  ) : (
                    (template?.id === 'claude-code-dsh' ||
                      template?.id === 'opencode-compatible' ||
                      template?.id === 'translate-config') && (
                      <Link
                        to='/portal/guides'
                        search={{ doc: 'translation-and-api' }}
                        className='text-primary ml-auto inline-flex items-center gap-1 text-xs font-medium underline-offset-4 hover:underline'
                      >
                        <span>{t('portal.readOtherHarnessGuide')}</span>
                        <ArrowUpRight className='size-3.5' aria-hidden='true' />
                      </Link>
                    )
                  )}
                </div>
                <CodeBlock
                  key={`${model?.id}:${template.id}:${selectedKey?.id}`}
                  code={template.code(base, model!.id, selectedKey?.maskedKey || 'ah-••••••••')}
                  language={template.language}
                  className='max-w-full overflow-x-auto'
                />
              </>
            ) : (
              <p className='text-muted-foreground py-8 text-sm'>
                {(channelID ? channels.error : models.error)?.message ||
                  t((channelID ? channels.isLoading : models.isLoading) ? 'portal.models' : 'portal.noTemplate')}
              </p>
            )}
          </div>
        </div>

        <div className='border-border/60 flex flex-wrap items-center justify-between gap-2 border-t pt-3 text-xs'>
          <p className='text-muted-foreground max-w-[48ic] leading-relaxed'>{t('portal.safetyRedlineShort')}</p>
          <Link
            to='/portal/guides'
            search={{ doc: 'why-kiki-and-rules' }}
            className='text-primary inline-flex shrink-0 items-center gap-1 font-medium underline-offset-4 hover:underline'
          >
            <span>{t('portal.viewExternalSafetyGuide')}</span>
            <ArrowUpRight className='size-3.5' aria-hidden='true' />
          </Link>
        </div>
      </CardContent>
    </Card>
  );
}
