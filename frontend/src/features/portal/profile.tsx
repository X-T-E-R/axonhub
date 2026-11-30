import { useEffect, useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { useAuthStore } from '@/stores/authStore';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { cn } from '@/lib/utils';
import { useOIDCProviders } from '@/features/auth/data/auth';
import OidcManagement from '@/features/settings/security/oidc-management';
import { portalRequest, UPDATE_LAB_GROUP_MUTATION, type PortalIdentity } from './data';
import type { PortalLabGroup } from './portal-helpers';

const LAB_GROUP_OPTIONS: { id: PortalLabGroup; labelKey: string; testId: string }[] = [
  { id: 'ren-group', labelKey: 'portal.cohorts.renGroup', testId: 'profile-lab-group-ren' },
  { id: 'cao-group', labelKey: 'portal.cohorts.caoGroup', testId: 'profile-lab-group-cao' },
];

function normalizeLabGroupChoice(cohort?: string | null): PortalLabGroup | '' {
  const normalized = (cohort || '').trim().toLowerCase();
  if (normalized === 'ren-group' || normalized === 'cao-group') {
    return normalized;
  }
  return '';
}

export default function PortalProfile() {
  const { t } = useTranslation();
  const user = useAuthStore((s) => s.auth.user);
  const setUser = useAuthStore((s) => s.auth.setUser);
  const client = useQueryClient();
  const { data: providers = [] } = useOIDCProviders();
  const [firstName, setFirstName] = useState(user?.firstName || '');
  const [lastName, setLastName] = useState(user?.lastName || '');
  const [preferLanguage, setLanguage] = useState(
    user?.preferLanguage?.toLowerCase().startsWith('en') ? 'en' : 'zh'
  );
  const [labGroup, setLabGroup] = useState<PortalLabGroup | ''>(() => normalizeLabGroupChoice(user?.cohort));
  const [oldPassword, setOldPassword] = useState('');
  const [newPassword, setNewPassword] = useState('');

  useEffect(() => {
    window.scrollTo(0, 0);
  }, []);

  useEffect(() => {
    setLabGroup(normalizeLabGroupChoice(user?.cohort));
  }, [user?.cohort]);

  const canSwitchLabGroup = user?.accessMode === 'portal' && !user?.isOwner;
  const currentLabGroup = normalizeLabGroupChoice(user?.cohort);

  const labGroupMutation = useMutation({
    mutationFn: (nextGroup: PortalLabGroup) =>
      portalRequest<{ updateLabGroup: PortalIdentity }>(UPDATE_LAB_GROUP_MUTATION, { labGroup: nextGroup }),
    onSuccess: (data) => {
      const updated = data.updateLabGroup;
      if (user) {
        setUser({ ...user, cohort: updated.cohort });
      }
      setLabGroup(normalizeLabGroupChoice(updated.cohort));
      void client.invalidateQueries({ queryKey: ['me'] });
      void client.invalidateQueries({ queryKey: ['portal'] });
      toast.success(t('portal.labGroupSaved'));
    },
    onError: (err: Error) => {
      toast.error(err.message || t('portal.loadError'));
    },
  });

  const profile = useMutation({
    mutationFn: () =>
      portalRequest(
        'mutation Profile($firstName: String, $lastName: String, $preferLanguage: String) { updateProfile(firstName: $firstName, lastName: $lastName, preferLanguage: $preferLanguage) { id } }',
        { firstName, lastName, preferLanguage }
      ),
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: ['me'] });
    },
  });
  const password = useMutation({
    mutationFn: () =>
      portalRequest(
        'mutation Password($oldPassword: String, $newPassword: String!) { updatePassword(oldPassword: $oldPassword, newPassword: $newPassword) }',
        { oldPassword: oldPassword || null, newPassword }
      ),
    onSuccess: () => {
      setOldPassword('');
      setNewPassword('');
    },
  });
  return (
    <div className='max-w-xl space-y-8'>
      <div>
        <h1 className='text-2xl font-semibold'>{t('portal.profile')}</h1>
        <p className='text-muted-foreground mt-2 text-sm'>{user?.email}</p>
      </div>
      {canSwitchLabGroup && (
        <form
          data-testid='profile-lab-group-form'
          className='border-border/75 bg-card space-y-4 rounded-xl border p-5'
          onSubmit={(e) => {
            e.preventDefault();
            if (!labGroup || labGroup === currentLabGroup) return;
            labGroupMutation.mutate(labGroup);
          }}
        >
          <div className='space-y-1'>
            <h2 className='text-base font-semibold'>{t('portal.labGroupTitle')}</h2>
            <p className='text-muted-foreground text-xs leading-relaxed'>{t('portal.labGroupDesc')}</p>
          </div>
          <div role='radiogroup' aria-label={t('portal.labGroupTitle')} className='grid grid-cols-2 gap-2.5'>
            {LAB_GROUP_OPTIONS.map((grp) => {
              const selected = labGroup === grp.id;
              return (
                <button
                  key={grp.id}
                  type='button'
                  role='radio'
                  aria-checked={selected}
                  data-testid={grp.testId}
                  onClick={() => setLabGroup(grp.id)}
                  className={cn(
                    'min-h-10 rounded-lg border px-3 text-sm font-medium transition-colors',
                    selected
                      ? 'border-primary bg-primary/10 text-foreground'
                      : 'border-border bg-background text-muted-foreground hover:text-foreground'
                  )}
                >
                  {t(grp.labelKey)}
                </button>
              );
            })}
          </div>
          <p className='text-muted-foreground text-xs leading-relaxed'>{t('portal.labGroupKeepKeyHint')}</p>
          {labGroupMutation.error && (
            <p role='alert' className='text-destructive text-sm'>
              {labGroupMutation.error.message}
            </p>
          )}
          {labGroupMutation.isSuccess && (
            <p role='status' data-testid='profile-lab-group-saved' className='text-primary text-sm'>
              {t('portal.labGroupSaved')}
            </p>
          )}
          <Button
            type='submit'
            data-testid='profile-lab-group-save'
            disabled={!labGroup || labGroup === currentLabGroup || labGroupMutation.isPending}
          >
            {t('portal.labGroupSave')}
          </Button>
        </form>
      )}
      <form
        className='space-y-4'
        onSubmit={(e) => {
          e.preventDefault();
          profile.mutate();
        }}
      >
        <div className='space-y-2'>
          <Label htmlFor='first-name'>{t('portal.firstName')}</Label>
          <Input id='first-name' value={firstName} onChange={(e) => setFirstName(e.target.value)} />
        </div>
        <div className='space-y-2'>
          <Label htmlFor='last-name'>{t('portal.lastName')}</Label>
          <Input id='last-name' value={lastName} onChange={(e) => setLastName(e.target.value)} />
        </div>
        <div className='space-y-2'>
          <Label htmlFor='language'>{t('portal.language')}</Label>
          <select
            id='language'
            value={preferLanguage}
            onChange={(e) => setLanguage(e.target.value)}
            className='bg-background w-full rounded-md border p-2'
          >
            <option value='en'>English</option>
            <option value='zh'>简体中文</option>
          </select>
        </div>
        {profile.error && (
          <p role='alert' className='text-destructive text-sm'>
            {profile.error.message}
          </p>
        )}
        {profile.isSuccess && (
          <p role='status' className='text-sm'>
            {t('portal.saved')}
          </p>
        )}
        <Button type='submit' disabled={profile.isPending}>
          {t('portal.save')}
        </Button>
      </form>
      <form
        className='space-y-4 border-t pt-6'
        onSubmit={(e) => {
          e.preventDefault();
          password.mutate();
        }}
      >
        <h2 className='text-lg font-semibold'>{t('portal.password')}</h2>
        {user?.hasPassword && (
          <div className='space-y-2'>
            <Label htmlFor='old-password'>{t('portal.oldPassword')}</Label>
            <Input
              id='old-password'
              type='password'
              autoComplete='current-password'
              required
              value={oldPassword}
              onChange={(e) => setOldPassword(e.target.value)}
            />
          </div>
        )}
        <div className='space-y-2'>
          <Label htmlFor='new-password'>{t('portal.newPassword')}</Label>
          <Input
            id='new-password'
            type='password'
            autoComplete='new-password'
            required
            minLength={8}
            maxLength={72}
            value={newPassword}
            onChange={(e) => setNewPassword(e.target.value)}
          />
        </div>
        {password.error && (
          <p role='alert' className='text-destructive text-sm'>
            {password.error.message}
          </p>
        )}
        {password.isSuccess && <p role='status'>{t('portal.saved')}</p>}
        <Button type='submit' disabled={password.isPending}>
          {t('portal.password')}
        </Button>
      </form>
      {providers.length > 0 && <OidcManagement providers={providers} portal />}
    </div>
  );
}
