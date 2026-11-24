import { useState } from 'react';
import { ArrowDown, ArrowUp, Plus, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { Textarea } from '@/components/ui/textarea';
import type { PortalModelSeriesRule } from '@/features/portal/data';

interface PortalModelSeriesEditorProps {
  series: PortalModelSeriesRule[];
  autoIncludeUnmatchedModels: boolean;
  onChangeSeries: (next: PortalModelSeriesRule[]) => void;
  onChangeAutoInclude: (next: boolean) => void;
}

const STATUS_OVERRIDES = [
  { value: '', labelKey: 'portal.admin.statusAuto' },
  { value: 'abundant', labelKey: 'portal.availability.abundant' },
  { value: 'healthy', labelKey: 'portal.availability.healthy' },
  { value: 'limited', labelKey: 'portal.availability.limited' },
  { value: 'maintenance', labelKey: 'portal.availability.maintenance' },
  { value: 'unavailable', labelKey: 'portal.availability.unavailable' },
];

function reindexOrder(items: PortalModelSeriesRule[]): PortalModelSeriesRule[] {
  return items.map((item, idx) => ({ ...item, order: (idx + 1) * 10 }));
}

export function PortalModelSeriesEditor({
  series,
  autoIncludeUnmatchedModels,
  onChangeSeries,
  onChangeAutoInclude,
}: PortalModelSeriesEditorProps) {
  const { t } = useTranslation();
  const [selectedIndex, setSelectedIndex] = useState(0);
  const safeIndex = series.length > 0 ? Math.min(selectedIndex, series.length - 1) : -1;
  const active = safeIndex >= 0 ? series[safeIndex] : null;

  function patchActive(patch: Partial<PortalModelSeriesRule>) {
    if (safeIndex < 0) return;
    onChangeSeries(series.map((item, idx) => (idx === safeIndex ? { ...item, ...patch } : item)));
  }

  function addSeries() {
    const slug = `series-${Date.now().toString(36)}`;
    const next = reindexOrder([
      ...series,
      {
        slug,
        title: t('portal.admin.newSeriesTitle'),
        subtitle: '',
        badge: '',
        modelPatterns: [],
        whenToUse: '',
        expectedQuota: '',
        statusOverride: '',
        published: true,
        order: (series.length + 1) * 10,
      },
    ]);
    onChangeSeries(next);
    setSelectedIndex(next.length - 1);
  }

  function moveSeries(index: number, delta: -1 | 1) {
    const target = index + delta;
    if (target < 0 || target >= series.length) return;
    const copy = [...series];
    const [moved] = copy.splice(index, 1);
    copy.splice(target, 0, moved);
    onChangeSeries(reindexOrder(copy));
    setSelectedIndex(target);
  }

  function removeSeries(index: number) {
    const next = reindexOrder(series.filter((_, idx) => idx !== index));
    onChangeSeries(next);
    setSelectedIndex(Math.max(0, Math.min(index, next.length - 1)));
  }

  return (
    <div className='space-y-5'>
      <div className='border-border/70 flex flex-wrap items-center justify-between gap-4 border-b pb-4'>
        <Label className='flex items-center gap-2.5 text-sm'>
          <Switch checked={autoIncludeUnmatchedModels} onCheckedChange={onChangeAutoInclude} />
          <span>{t('portal.admin.autoIncludeUnmatched')}</span>
        </Label>
        <Button type='button' variant='outline' size='sm' onClick={addSeries}>
          <Plus className='mr-1.5 size-4' aria-hidden='true' />
          {t('portal.admin.addModelSeries')}
        </Button>
      </div>

      <div className='grid gap-6 md:grid-cols-[240px_minmax(0,1fr)]'>
        <nav aria-label={t('portal.admin.tabModelSeries')} className='space-y-1'>
          {series.length === 0 ? (
            <p className='text-muted-foreground py-4 text-xs'>{t('portal.noSeriesAvailable')}</p>
          ) : (
            series.map((item, idx) => (
              <div
                key={`${item.slug}-${idx}`}
                className={`flex items-center gap-1 rounded-md px-2 py-1.5 text-sm ${
                  idx === safeIndex ? 'bg-accent text-foreground font-medium' : 'hover:bg-muted text-muted-foreground'
                }`}
              >
                <button
                  type='button'
                  onClick={() => setSelectedIndex(idx)}
                  className='min-w-0 flex-1 truncate text-left'
                >
                  <span>{item.title || item.slug}</span>
                  {!item.published && <span className='text-muted-foreground ml-1.5 text-xs'>({t('portal.admin.hidden')})</span>}
                </button>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='size-7 shrink-0'
                  disabled={idx === 0}
                  aria-label={t('portal.admin.moveUp')}
                  onClick={() => moveSeries(idx, -1)}
                >
                  <ArrowUp className='size-3.5' aria-hidden='true' />
                </Button>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='size-7 shrink-0'
                  disabled={idx === series.length - 1}
                  aria-label={t('portal.admin.moveDown')}
                  onClick={() => moveSeries(idx, 1)}
                >
                  <ArrowDown className='size-3.5' aria-hidden='true' />
                </Button>
              </div>
            ))
          )}
        </nav>

        {active && (
          <div className='min-w-0 space-y-4'>
            <div className='grid gap-3 sm:grid-cols-2'>
              <div className='space-y-1.5'>
                <Label htmlFor='series-slug'>{t('portal.slug')}</Label>
                <Input
                  id='series-slug'
                  className='font-mono text-sm'
                  value={active.slug}
                  onChange={(e) => patchActive({ slug: e.target.value })}
                />
              </div>
              <div className='space-y-1.5'>
                <Label htmlFor='series-title'>{t('portal.documentTitle')}</Label>
                <Input id='series-title' value={active.title} onChange={(e) => patchActive({ title: e.target.value })} />
              </div>
              <div className='space-y-1.5'>
                <Label htmlFor='series-subtitle'>{t('portal.admin.subtitle')}</Label>
                <Input id='series-subtitle' value={active.subtitle} onChange={(e) => patchActive({ subtitle: e.target.value })} />
              </div>
              <div className='space-y-1.5'>
                <Label htmlFor='series-badge'>{t('portal.admin.badge')}</Label>
                <Input id='series-badge' value={active.badge} onChange={(e) => patchActive({ badge: e.target.value })} />
              </div>
            </div>

            <div className='space-y-1.5'>
              <Label htmlFor='series-patterns'>{t('portal.admin.modelPatterns')}</Label>
              <Input
                id='series-patterns'
                className='font-mono text-sm'
                placeholder='gemini-4-neon, gemini-4-neon*'
                value={active.modelPatterns.join(', ')}
                onChange={(e) =>
                  patchActive({
                    modelPatterns: e.target.value
                      .split(/[,\n]+/)
                      .map((s) => s.trim())
                      .filter(Boolean),
                  })
                }
              />
              <p className='text-muted-foreground text-xs'>{t('portal.admin.modelPatternsHint')}</p>
            </div>

            <div className='grid gap-3 sm:grid-cols-2'>
              <div className='space-y-1.5'>
                <Label htmlFor='series-when'>{t('portal.admin.whenToUse')}</Label>
                <Textarea
                  id='series-when'
                  rows={3}
                  value={active.whenToUse}
                  onChange={(e) => patchActive({ whenToUse: e.target.value })}
                />
              </div>
              <div className='space-y-1.5'>
                <Label htmlFor='series-quota'>{t('portal.admin.expectedQuota')}</Label>
                <Textarea
                  id='series-quota'
                  rows={3}
                  value={active.expectedQuota}
                  onChange={(e) => patchActive({ expectedQuota: e.target.value })}
                />
              </div>
            </div>

            <div className='flex flex-wrap items-center justify-between gap-4 pt-1'>
              <div className='flex flex-wrap items-center gap-4'>
                <Label className='flex items-center gap-2 text-sm'>
                  <Switch checked={active.published} onCheckedChange={(published) => patchActive({ published })} />
                  <span>{t('portal.published')}</span>
                </Label>

                <div className='flex items-center gap-2'>
                  <Label htmlFor='series-status-override' className='text-sm'>
                    {t('portal.admin.statusOverride')}
                  </Label>
                  <select
                    id='series-status-override'
                    className='bg-background h-9 rounded-md border px-2.5 text-sm'
                    value={active.statusOverride || ''}
                    onChange={(e) => patchActive({ statusOverride: e.target.value })}
                  >
                    {STATUS_OVERRIDES.map((opt) => (
                      <option key={opt.value || 'auto'} value={opt.value}>
                        {t(opt.labelKey)}
                      </option>
                    ))}
                  </select>
                </div>
              </div>

              <Button type='button' variant='ghost' size='sm' className='text-destructive' onClick={() => removeSeries(safeIndex)}>
                <Trash2 className='mr-1.5 size-4' aria-hidden='true' />
                {t('portal.delete')}
              </Button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
