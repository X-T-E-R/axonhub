import { useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { Copy, Link2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Skeleton } from '@/components/ui/skeleton';
import { PortalTable } from '@/features/portal/table';
import { RegistrationSettings } from '@/features/system/components/registration-settings';
import {
  CREATE_INVITE,
  INVITES_QUERY,
  REVOKE_INVITE,
  type RegistrationGroup,
  type RegistrationInvite,
  type RegistrationInviteInput,
} from '../data/registration';

export function UsersInviteDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const { t } = useTranslation();
  // Mount the working form only while open: generated plaintext never remains in
  // a hidden dialog or React Query's mutation cache after closing it.
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='max-h-[90dvh] overflow-y-auto sm:max-w-5xl' aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle>{t('registration.invites')}</DialogTitle>
        </DialogHeader>
        {open && <InviteManager />}
      </DialogContent>
    </Dialog>
  );
}

function InviteManager() {
  const { t, i18n } = useTranslation();
  const [projectID, setProjectID] = useState('');
  const [maxUses, setMaxUses] = useState(1);
  const [expiresAt, setExpiresAt] = useState('');
  const [cohort, setCohort] = useState('lab-core');
  const [customCode, setCustomCode] = useState('');
  const [note, setNote] = useState('');
  const [code, setCode] = useState('');

  const query = useQuery({
    queryKey: ['registration-invites'],
    queryFn: () => graphqlRequest<{ registrationGroups: RegistrationGroup[]; registrationInvites: RegistrationInvite[] }>(INVITES_QUERY),
    staleTime: 0,
  });

  const create = useMutation({
    mutationFn: async () => {
      const trimmedCustomCode = customCode.trim();
      const input: RegistrationInviteInput = {
        projectID: Number(projectID),
        maxUses,
        expiresAt: expiresAt ? new Date(expiresAt).toISOString() : null,
        cohort: cohort.trim(),
        note: note.trim(),
        ...(trimmedCustomCode ? { code: trimmedCustomCode } : {}),
      };
      // Keep only the one-time component state, never return plaintext into the mutation cache.
      const result = await graphqlRequest<{ createRegistrationInvite: { code: string } }>(CREATE_INVITE, { input });
      setCode(result.createRegistrationInvite.code);
    },
    onSuccess: () => {
      setCustomCode('');
      setNote('');
      void query.refetch();
    },
  });

  const revoke = useMutation({
    mutationFn: (id: number) => graphqlRequest(REVOKE_INVITE, { id }),
    onSuccess: () => {
      void query.refetch();
    },
  });

  const directInviteURL = code ? `${window.location.origin}/sign-up?invite=${encodeURIComponent(code)}` : '';

  async function copyText(value: string) {
    try {
      await navigator.clipboard.writeText(value);
      toast.success(t('portal.copied'));
    } catch {
      toast.error(t('portal.copyFailed'));
    }
  }

  return (
    <div className='space-y-5'>
      <RegistrationSettings />
      <form
        className='grid items-end gap-3 sm:grid-cols-2 lg:grid-cols-6'
        onSubmit={(event) => {
          event.preventDefault();
          setCode('');
          create.mutate();
        }}
      >
        <div className='space-y-1.5 lg:col-span-2'>
          <Label htmlFor='invite-group'>{t('registration.group')}</Label>
          <select
            id='invite-group'
            required
            className='bg-background h-9 w-full rounded-md border px-2 text-sm'
            value={projectID}
            onChange={(event) => setProjectID(event.target.value)}
          >
            <option value='' disabled>
              {t('registration.selectGroup')}
            </option>
            {query.data?.registrationGroups.map((group) => (
              <option key={group.id} value={group.id}>
                {group.name}
              </option>
            ))}
          </select>
        </div>

        <div className='space-y-1.5'>
          <Label htmlFor='invite-cohort'>{t('registration.cohort')}</Label>
          <Input
            id='invite-cohort'
            list='invite-cohort-presets'
            value={cohort}
            maxLength={64}
            placeholder='lab-core'
            onChange={(event) => setCohort(event.target.value)}
          />
          <datalist id='invite-cohort-presets'>
            <option value='lab-core' />
            <option value='collab-ext' />
            <option value='guest' />
          </datalist>
        </div>

        <div className='space-y-1.5'>
          <Label htmlFor='invite-uses'>{t('registration.maxUses')}</Label>
          <Input
            id='invite-uses'
            type='number'
            min={1}
            max={10000}
            required
            value={maxUses}
            onChange={(event) => setMaxUses(Number(event.target.value))}
          />
        </div>

        <div className='space-y-1.5 lg:col-span-2'>
          <Label htmlFor='invite-expiry'>{t('registration.expiresAt')}</Label>
          <Input id='invite-expiry' type='datetime-local' value={expiresAt} onChange={(event) => setExpiresAt(event.target.value)} />
        </div>

        <div className='space-y-1.5 sm:col-span-2 lg:col-span-2'>
          <Label htmlFor='invite-custom-code'>{t('registration.customCode')}</Label>
          <Input
            id='invite-custom-code'
            value={customCode}
            minLength={4}
            maxLength={128}
            pattern='[A-Za-z0-9._-]+'
            autoComplete='off'
            spellCheck={false}
            className='font-mono text-sm'
            placeholder={t('registration.customCodePlaceholder')}
            onChange={(event) => setCustomCode(event.target.value)}
          />
        </div>

        <div className='space-y-1.5 sm:col-span-2 lg:col-span-2'>
          <Label htmlFor='invite-note'>{t('registration.note')}</Label>
          <Input
            id='invite-note'
            value={note}
            maxLength={200}
            placeholder={t('registration.notePlaceholder')}
            onChange={(event) => setNote(event.target.value)}
          />
        </div>

        <div className='sm:col-span-2 lg:col-span-2'>
          <Button type='submit' className='w-full' disabled={!projectID || create.isPending}>
            {t('registration.generate')}
          </Button>
        </div>
      </form>

      {code && (
        <div className='space-y-3 rounded-lg border p-4'>
          <Label htmlFor='generated-invite'>{t('registration.copyOnce')}</Label>
          <div className='flex flex-wrap items-center gap-2'>
            <Input id='generated-invite' readOnly value={code} className='min-w-56 flex-1 font-mono text-xs' />
            <Button type='button' variant='outline' size='sm' onClick={() => void copyText(code)}>
              <Copy className='mr-1.5 size-3.5' aria-hidden='true' />
              {t('registration.copyInviteCode')}
            </Button>
            <Button type='button' variant='outline' size='sm' onClick={() => void copyText(directInviteURL)}>
              <Link2 className='mr-1.5 size-3.5' aria-hidden='true' />
              {t('registration.copyInviteLink')}
            </Button>
          </div>
        </div>
      )}

      {(query.error || create.error || revoke.error) && (
        <p role='alert' className='text-destructive text-sm'>
          {(query.error || create.error || revoke.error)?.message}
        </p>
      )}

      {query.isLoading ? (
        <Skeleton className='h-48 w-full' />
      ) : (
        <PortalTable
          data={query.data?.registrationInvites || []}
          columns={[
            {
              accessorKey: 'id',
              header: t('common.columns.id'),
              cell: ({ row }) => <span className='font-mono text-xs tabular-nums'>#{row.original.id}</span>,
            },
            { accessorKey: 'groupName', header: t('registration.group') },
            {
              accessorKey: 'cohort',
              header: t('registration.cohort'),
              cell: ({ row }) =>
                row.original.cohort ? (
                  <Badge variant='secondary' className='font-mono text-xs'>
                    {row.original.cohort}
                  </Badge>
                ) : (
                  <span className='text-muted-foreground text-xs'>—</span>
                ),
            },
            {
              accessorKey: 'note',
              header: t('registration.note'),
              cell: ({ row }) => (
                <span className='text-muted-foreground block max-w-44 truncate text-xs' title={row.original.note || undefined}>
                  {row.original.note || '—'}
                </span>
              ),
            },
            { id: 'status', header: t('portal.status'), cell: ({ row }) => t(`registration.${row.original.status}`) },
            {
              id: 'usage',
              header: t('registration.usage'),
              cell: ({ row }) => <span className='font-mono text-xs tabular-nums'>{row.original.usedUses} / {row.original.maxUses}</span>,
            },
            {
              id: 'expiry',
              header: t('registration.expiresAt'),
              cell: ({ row }) =>
                row.original.expiresAt ? new Date(row.original.expiresAt).toLocaleString(i18n.language) : t('registration.noExpiry'),
            },
            {
              id: 'actions',
              header: t('portal.actions'),
              cell: ({ row }) => (
                <Button
                  variant='ghost'
                  size='sm'
                  disabled={row.original.status === 'revoked' || revoke.isPending}
                  onClick={() => revoke.mutate(row.original.id)}
                >
                  {t('registration.revoke')}
                </Button>
              ),
            },
          ]}
        />
      )}
    </div>
  );
}
