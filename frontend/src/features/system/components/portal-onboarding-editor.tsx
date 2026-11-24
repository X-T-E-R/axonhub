import { ArrowDown, ArrowUp, Plus, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import type { PortalDownloadLink, PortalOnboardingSettings, PortalOnboardingStep } from '@/features/portal/data';

interface PortalOnboardingEditorProps {
  onboarding: PortalOnboardingSettings;
  onChange: (next: PortalOnboardingSettings) => void;
}

function moveItem<T>(list: T[], index: number, delta: -1 | 1): T[] {
  const target = index + delta;
  if (target < 0 || target >= list.length) return list;
  const copy = [...list];
  const [item] = copy.splice(index, 1);
  copy.splice(target, 0, item);
  return copy;
}

function StepListEditor({
  heading,
  steps,
  onChange,
  addLabel,
}: {
  heading: string;
  steps: PortalOnboardingStep[];
  onChange: (next: PortalOnboardingStep[]) => void;
  addLabel: string;
}) {
  const { t } = useTranslation();

  function patchStep(index: number, patch: Partial<PortalOnboardingStep>) {
    onChange(steps.map((s, idx) => (idx === index ? { ...s, ...patch } : s)));
  }

  return (
    <section className='space-y-3'>
      <div className='flex items-center justify-between gap-2'>
        <h3 className='text-foreground text-sm font-semibold'>{heading}</h3>
        <Button
          type='button'
          variant='outline'
          size='sm'
          onClick={() => onChange([...steps, { title: t('portal.admin.newStepTitle'), description: '', code: '' }])}
        >
          <Plus className='mr-1.5 size-3.5' aria-hidden='true' />
          {addLabel}
        </Button>
      </div>
      <div className='border-border/70 divide-border/60 divide-y border-y'>
        {steps.map((step, idx) => (
          <div key={idx} className='space-y-2.5 py-3.5'>
            <div className='flex items-center justify-between gap-2'>
              <span className='text-muted-foreground font-mono text-xs tabular-nums'>#{idx + 1}</span>
              <div className='flex items-center gap-1'>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='size-7'
                  disabled={idx === 0}
                  aria-label={t('portal.admin.moveUp')}
                  onClick={() => onChange(moveItem(steps, idx, -1))}
                >
                  <ArrowUp className='size-3.5' aria-hidden='true' />
                </Button>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='size-7'
                  disabled={idx === steps.length - 1}
                  aria-label={t('portal.admin.moveDown')}
                  onClick={() => onChange(moveItem(steps, idx, 1))}
                >
                  <ArrowDown className='size-3.5' aria-hidden='true' />
                </Button>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='text-destructive size-7'
                  aria-label={t('portal.delete')}
                  onClick={() => onChange(steps.filter((_, i) => i !== idx))}
                >
                  <Trash2 className='size-3.5' aria-hidden='true' />
                </Button>
              </div>
            </div>
            <Input
              aria-label={t('portal.documentTitle')}
              placeholder={t('portal.documentTitle')}
              value={step.title}
              onChange={(e) => patchStep(idx, { title: e.target.value })}
            />
            <Textarea
              rows={2}
              aria-label={t('common.columns.description')}
              placeholder={t('common.columns.description')}
              value={step.description}
              onChange={(e) => patchStep(idx, { description: e.target.value })}
            />
            <Input
              className='font-mono text-xs'
              aria-label={t('portal.admin.stepCode')}
              placeholder={t('portal.admin.stepCodePlaceholder')}
              value={step.code}
              onChange={(e) => patchStep(idx, { code: e.target.value })}
            />
          </div>
        ))}
      </div>
    </section>
  );
}

export function PortalOnboardingEditor({ onboarding, onChange }: PortalOnboardingEditorProps) {
  const { t } = useTranslation();

  function patchDownload(index: number, patch: Partial<PortalDownloadLink>) {
    onChange({
      ...onboarding,
      downloads: onboarding.downloads.map((d, idx) => (idx === index ? { ...d, ...patch } : d)),
    });
  }

  return (
    <div className='space-y-6'>
      <div className='grid gap-4 md:grid-cols-2'>
        <div className='space-y-1.5'>
          <Label htmlFor='onboarding-hero-title'>{t('portal.admin.heroTitle')}</Label>
          <Input
            id='onboarding-hero-title'
            value={onboarding.heroTitle}
            onChange={(e) => onChange({ ...onboarding, heroTitle: e.target.value })}
          />
        </div>
        <div className='space-y-1.5'>
          <Label htmlFor='onboarding-skills-hint'>{t('portal.admin.skillsHint')}</Label>
          <Input
            id='onboarding-skills-hint'
            value={onboarding.skillsHint}
            onChange={(e) => onChange({ ...onboarding, skillsHint: e.target.value })}
          />
        </div>
      </div>

      <div className='space-y-1.5'>
        <Label htmlFor='onboarding-hero-subtitle'>{t('portal.admin.heroSubtitle')}</Label>
        <Textarea
          id='onboarding-hero-subtitle'
          rows={2}
          value={onboarding.heroSubtitle}
          onChange={(e) => onChange({ ...onboarding, heroSubtitle: e.target.value })}
        />
      </div>

      {/* Download Links CRUD */}
      <section className='space-y-3'>
        <div className='flex items-center justify-between gap-2'>
          <h3 className='text-foreground text-sm font-semibold'>{t('portal.admin.downloadLinks')}</h3>
          <Button
            type='button'
            variant='outline'
            size='sm'
            onClick={() =>
              onChange({
                ...onboarding,
                downloads: [...onboarding.downloads, { platform: 'windows', label: 'Windows x64', url: 'https://', note: '' }],
              })
            }
          >
            <Plus className='mr-1.5 size-3.5' aria-hidden='true' />
            {t('portal.admin.addDownload')}
          </Button>
        </div>

        {onboarding.downloads.length === 0 ? (
          <p className='text-muted-foreground border-border/70 border-y py-4 text-xs'>{t('portal.admin.noDownloads')}</p>
        ) : (
          <div className='border-border/70 divide-border/60 divide-y border-y'>
            {onboarding.downloads.map((dl, idx) => (
              <div key={idx} className='grid items-center gap-2 py-3 sm:grid-cols-[120px_1fr_1.4fr_1fr_auto]'>
                <Input
                  aria-label={t('portal.admin.platform')}
                  placeholder='windows / macos / linux'
                  value={dl.platform}
                  onChange={(e) => patchDownload(idx, { platform: e.target.value })}
                />
                <Input
                  aria-label={t('portal.admin.downloadLabel')}
                  placeholder='Windows 安装包'
                  value={dl.label}
                  onChange={(e) => patchDownload(idx, { label: e.target.value })}
                />
                <Input
                  aria-label='URL'
                  className='font-mono text-xs'
                  placeholder='https://...'
                  value={dl.url}
                  onChange={(e) => patchDownload(idx, { url: e.target.value })}
                />
                <Input
                  aria-label={t('registration.note')}
                  placeholder={t('portal.admin.downloadNote')}
                  value={dl.note}
                  onChange={(e) => patchDownload(idx, { note: e.target.value })}
                />
                <div className='flex items-center gap-1'>
                  <Button
                    type='button'
                    variant='ghost'
                    size='icon'
                    className='size-7'
                    disabled={idx === 0}
                    aria-label={t('portal.admin.moveUp')}
                    onClick={() => onChange({ ...onboarding, downloads: moveItem(onboarding.downloads, idx, -1) })}
                  >
                    <ArrowUp className='size-3.5' aria-hidden='true' />
                  </Button>
                  <Button
                    type='button'
                    variant='ghost'
                    size='icon'
                    className='size-7'
                    disabled={idx === onboarding.downloads.length - 1}
                    aria-label={t('portal.admin.moveDown')}
                    onClick={() => onChange({ ...onboarding, downloads: moveItem(onboarding.downloads, idx, 1) })}
                  >
                    <ArrowDown className='size-3.5' aria-hidden='true' />
                  </Button>
                  <Button
                    type='button'
                    variant='ghost'
                    size='icon'
                    className='text-destructive size-7'
                    aria-label={t('portal.delete')}
                    onClick={() =>
                      onChange({ ...onboarding, downloads: onboarding.downloads.filter((_, i) => i !== idx) })
                    }
                  >
                    <Trash2 className='size-3.5' aria-hidden='true' />
                  </Button>
                </div>
              </div>
            ))}
          </div>
        )}
      </section>

      <StepListEditor
        heading={t('portal.admin.quickstartSteps')}
        steps={onboarding.quickstartSteps}
        onChange={(quickstartSteps) => onChange({ ...onboarding, quickstartSteps })}
        addLabel={t('portal.admin.addStep')}
      />

      <StepListEditor
        heading={t('portal.admin.wechatSteps')}
        steps={onboarding.wechatSteps}
        onChange={(wechatSteps) => onChange({ ...onboarding, wechatSteps })}
        addLabel={t('portal.admin.addStep')}
      />
    </div>
  );
}
