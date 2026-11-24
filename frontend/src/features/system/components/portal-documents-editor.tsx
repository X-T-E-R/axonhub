import { useState } from 'react';
import { ArrowDown, ArrowUp, Plus, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { Textarea } from '@/components/ui/textarea';
import type { PortalDocument } from '@/features/portal/data';
import { PortalMarkdown } from '@/features/portal/markdown';

interface PortalDocumentsEditorProps {
  announcements: PortalDocument[];
  guides: PortalDocument[];
  onChange: (category: 'announcements' | 'guides', docs: PortalDocument[]) => void;
}

function reindexDocs(docs: PortalDocument[]): PortalDocument[] {
  return docs.map((d, idx) => ({ ...d, order: (idx + 1) * 10 }));
}

export function PortalDocumentsEditor({ announcements, guides, onChange }: PortalDocumentsEditorProps) {
  const { t } = useTranslation();
  const [category, setCategory] = useState<'announcements' | 'guides'>('guides');
  const [selected, setSelected] = useState(0);

  const list = category === 'announcements' ? announcements : guides;
  const safeSelected = list.length > 0 ? Math.min(selected, list.length - 1) : -1;
  const doc = safeSelected >= 0 ? list[safeSelected] : null;

  function patchDoc(patch: Partial<PortalDocument>) {
    if (safeSelected < 0) return;
    onChange(
      category,
      list.map((d, idx) => (idx === safeSelected ? { ...d, ...patch } : d))
    );
  }

  function moveDoc(index: number, delta: -1 | 1) {
    const target = index + delta;
    if (target < 0 || target >= list.length) return;
    const copy = [...list];
    const [moved] = copy.splice(index, 1);
    copy.splice(target, 0, moved);
    onChange(category, reindexDocs(copy));
    setSelected(target);
  }

  return (
    <div className='space-y-4'>
      <div className='flex flex-wrap items-center gap-3'>
        <select
          aria-label={t('portal.portalSettings')}
          className='bg-background h-9 rounded-md border px-3 text-sm'
          value={category}
          onChange={(e) => {
            setCategory(e.target.value as 'announcements' | 'guides');
            setSelected(0);
          }}
        >
          <option value='announcements'>{t('portal.announcement')}</option>
          <option value='guides'>{t('portal.tutorial')}</option>
        </select>

        <Button
          type='button'
          variant='outline'
          size='sm'
          onClick={() => {
            const next = reindexDocs([
              ...list,
              {
                slug: `doc-${Date.now().toString(36)}`,
                title: t('portal.documentTitle'),
                markdown: '',
                published: true,
                pinned: false,
                order: (list.length + 1) * 10,
              },
            ]);
            onChange(category, next);
            setSelected(next.length - 1);
          }}
        >
          <Plus className='mr-1.5 size-4' aria-hidden='true' />
          {t('portal.addDocument')}
        </Button>
      </div>

      <div className='grid gap-6 md:grid-cols-[230px_minmax(0,1fr)]'>
        <nav className='space-y-1'>
          {list.length === 0 ? (
            <p className='text-muted-foreground py-4 text-xs'>{t('portal.noContent')}</p>
          ) : (
            list.map((d, i) => (
              <div
                key={`${d.slug}-${i}`}
                className={`flex items-center gap-1 rounded-md px-2 py-1.5 text-sm ${
                  i === safeSelected ? 'bg-accent text-foreground font-medium' : 'hover:bg-muted text-muted-foreground'
                }`}
              >
                <button type='button' className='min-w-0 flex-1 truncate text-left' onClick={() => setSelected(i)}>
                  {d.title}
                </button>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='size-7 shrink-0'
                  disabled={i === 0}
                  aria-label={t('portal.admin.moveUp')}
                  onClick={() => moveDoc(i, -1)}
                >
                  <ArrowUp className='size-3.5' aria-hidden='true' />
                </Button>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='size-7 shrink-0'
                  disabled={i === list.length - 1}
                  aria-label={t('portal.admin.moveDown')}
                  onClick={() => moveDoc(i, 1)}
                >
                  <ArrowDown className='size-3.5' aria-hidden='true' />
                </Button>
              </div>
            ))
          )}
        </nav>

        {doc && (
          <div className='min-w-0 space-y-4'>
            <div className='grid gap-3 md:grid-cols-2'>
              <div className='space-y-1'>
                <Label htmlFor='doc-slug'>{t('portal.slug')}</Label>
                <Input id='doc-slug' className='font-mono text-sm' value={doc.slug} onChange={(e) => patchDoc({ slug: e.target.value })} />
              </div>
              <div className='space-y-1'>
                <Label htmlFor='doc-title'>{t('portal.documentTitle')}</Label>
                <Input id='doc-title' value={doc.title} onChange={(e) => patchDoc({ title: e.target.value })} />
              </div>
            </div>

            <div className='flex flex-wrap items-center justify-between gap-4'>
              <div className='flex flex-wrap items-center gap-4'>
                <Label className='flex items-center gap-2 text-sm'>
                  <Switch checked={doc.published} onCheckedChange={(published) => patchDoc({ published })} />
                  {t('portal.published')}
                </Label>
                <Label className='flex items-center gap-2 text-sm'>
                  <Switch checked={doc.pinned} onCheckedChange={(pinned) => patchDoc({ pinned })} />
                  {t('portal.pinned')}
                </Label>
              </div>
              <Button
                type='button'
                variant='ghost'
                size='sm'
                className='text-destructive'
                onClick={() => {
                  const next = reindexDocs(list.filter((_, idx) => idx !== safeSelected));
                  onChange(category, next);
                  setSelected(Math.max(0, Math.min(safeSelected, next.length - 1)));
                }}
              >
                <Trash2 className='mr-1.5 size-4' aria-hidden='true' />
                {t('portal.delete')}
              </Button>
            </div>

            <div className='grid min-w-0 gap-4 lg:grid-cols-2'>
              <div className='space-y-2'>
                <Label htmlFor='doc-markdown'>{t('portal.markdown')}</Label>
                <Textarea
                  id='doc-markdown'
                  className='min-h-80 font-mono text-sm'
                  value={doc.markdown}
                  onChange={(e) => patchDoc({ markdown: e.target.value })}
                />
              </div>
              <div className='min-w-0 space-y-2'>
                <Label>{t('portal.preview')}</Label>
                <div className='max-h-[480px] overflow-auto rounded-lg border p-4'>
                  <PortalMarkdown>{doc.markdown}</PortalMarkdown>
                </div>
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
