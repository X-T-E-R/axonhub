import { createContext, useContext, useEffect, useState } from 'react';
import { Link, Outlet, useRouterState } from '@tanstack/react-router';
import {
  ArrowUpRight,
  BarChart3,
  BookOpen,
  Compass,
  KeyRound,
  Layers,
  LogOut,
  Menu,
  MessageSquareWarning,
  Package,
  User as UserIcon,
} from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { useAuthStore } from '@/stores/authStore';
import { Button } from '@/components/ui/button';
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '@/components/ui/sheet';
import { Skeleton } from '@/components/ui/skeleton';
import { TooltipProvider } from '@/components/ui/tooltip';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { cn } from '@/lib/utils';
import { useMe, useSignOut } from '@/features/auth/data/auth';
import { useSystemStatus } from '@/features/auth/data/initialization';
import { GROUPS_QUERY, usePortalQuery, type PortalGroup } from './data';
import { PortalBrandMark } from './brand-mark';
import { canAccessPortalAdminUsage, managementLandingPath } from './entry';
import { PortalFeedbackProvider, usePortalFeedback } from './feedback-dialog';
import { cohortLabelKey } from './portal-helpers';

const GroupContext = createContext<PortalGroup | undefined>(undefined);
export const usePortalGroup = () => useContext(GroupContext);

export function PortalError({ error, retry }: { error: unknown; retry: () => void }) {
  const { t } = useTranslation();
  return (
    <div role='alert' className='border-destructive/40 bg-card space-y-3 rounded-xl border p-6'>
      <h2 className='text-base font-semibold'>{t('portal.loadError')}</h2>
      <p className='text-muted-foreground text-sm'>{error instanceof Error ? error.message : ''}</p>
      <Button variant='outline' onClick={retry}>
        {t('portal.retry')}
      </Button>
    </div>
  );
}

export function PortalEmpty({ title, description, children }: { title: string; description?: string; children?: React.ReactNode }) {
  return (
    <section className='border-border/70 flex min-h-48 flex-col items-center justify-center gap-3 border-y px-6 py-10 text-center'>
      <Layers className='text-muted-foreground size-7' aria-hidden='true' />
      <h2 className='text-base font-semibold'>{title}</h2>
      {description && <p className='text-muted-foreground max-w-md text-sm leading-relaxed'>{description}</p>}
      {children}
    </section>
  );
}

const PORTAL_NAV_ITEMS = [
  { to: '/portal' as const, labelKey: 'portal.navOverview', icon: Compass, exact: true },
  { to: '/portal/models' as const, labelKey: 'portal.navModels', icon: Layers, exact: false },
  { to: '/portal/guides' as const, labelKey: 'portal.navGuides', icon: BookOpen, exact: false },
  { to: '/portal/skills' as const, labelKey: 'portal.skills', icon: Package, exact: false },
  { to: '/portal/keys' as const, labelKey: 'portal.keys', icon: KeyRound, exact: false },
];

export function PortalLayout({ children }: { children?: React.ReactNode }) {
  return (
    <PortalFeedbackProvider>
      <PortalLayoutShell>{children}</PortalLayoutShell>
    </PortalFeedbackProvider>
  );
}

function PortalLayoutShell({ children }: { children?: React.ReactNode }) {
  const { t } = useTranslation();
  const { openFeedback } = usePortalFeedback();
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  const authUser = useAuthStore((s) => s.auth.user);
  const { data: meData } = useMe();
  const user = meData || authUser;
  const signOut = useSignOut();
  const { data: systemStatus } = useSystemStatus();
  const groups = usePortalQuery<{ groups: PortalGroup[] }>('groups', GROUPS_QUERY);
  const [selected, setSelected] = useState<number | null>(null);
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false);

  useEffect(() => {
    if (groups.data && !groups.data.groups.some((g) => g.id === selected)) {
      setSelected(groups.data.groups[0]?.id ?? null);
    }
  }, [groups.data, selected]);

  const group = groups.data?.groups.find((g) => g.id === selected);
  const brandName = systemStatus?.brandName?.trim() || 'AxonHub';
  const displayName = [user?.lastName, user?.firstName].filter(Boolean).join('') || user?.email || '';
  const consolePath = managementLandingPath(user);
  const showAdminUsageNav = canAccessPortalAdminUsage(user);
  const isAdminUsageRoute = pathname.startsWith('/portal/admin-usage');

  const renderNavLinks = (onNavigate?: () => void) => (
    <nav aria-label={t('portal.title')} className='space-y-4'>
      <div className='space-y-1'>
        {PORTAL_NAV_ITEMS.map((item) => {
          const Icon = item.icon;
          const active = item.exact
            ? pathname === item.to || pathname === `${item.to}/`
            : pathname.startsWith(item.to);
          return (
            <Link
              key={item.to}
              to={item.to}
              onClick={onNavigate}
              aria-current={active ? 'page' : undefined}
              className={cn(
                'flex min-h-10 items-center gap-2.5 rounded-lg px-3 py-2 text-sm transition-colors',
                active
                  ? 'bg-secondary text-foreground font-medium'
                  : 'text-muted-foreground hover:bg-secondary/60 hover:text-foreground'
              )}
            >
              <Icon className={cn('size-4 shrink-0', active ? 'text-primary' : 'text-muted-foreground')} aria-hidden='true' />
              <span className='truncate'>{t(item.labelKey)}</span>
            </Link>
          );
        })}
      </div>

      {showAdminUsageNav && (
        <div data-testid='portal-admin-nav-group' className='border-border/60 space-y-1 border-t pt-3'>
          <p className='text-muted-foreground px-3 pb-1 text-[11px] font-semibold tracking-wide uppercase'>
            {t('portal.adminUsage.navGroupLabel')}
          </p>
          <Link
            to='/portal/admin-usage'
            onClick={onNavigate}
            data-testid='portal-nav-admin-usage'
            aria-current={isAdminUsageRoute ? 'page' : undefined}
            className={cn(
              'flex min-h-10 items-center gap-2.5 rounded-lg px-3 py-2 text-sm transition-colors',
              isAdminUsageRoute
                ? 'bg-secondary text-foreground font-medium'
                : 'text-muted-foreground hover:bg-secondary/60 hover:text-foreground'
            )}
          >
            <BarChart3
              className={cn('size-4 shrink-0', isAdminUsageRoute ? 'text-primary' : 'text-muted-foreground')}
              aria-hidden='true'
            />
            <span className='truncate'>{t('portal.adminUsage.navTitle')}</span>
          </Link>
          {consolePath && (
            <Link
              to={consolePath}
              onClick={onNavigate}
              data-testid='portal-nav-console'
              className='text-muted-foreground hover:bg-secondary/60 hover:text-foreground flex min-h-10 items-center justify-between gap-2 rounded-lg px-3 py-2 text-sm transition-colors'
            >
              <span className='truncate'>{t('portal.adminUsage.consoleShortcut')}</span>
              <ArrowUpRight className='size-3.5 shrink-0 opacity-70' aria-hidden='true' />
            </Link>
          )}
        </div>
      )}
    </nav>
  );

  const cohortDisplay = user?.cohort ? (cohortLabelKey(user.cohort) ? t(cohortLabelKey(user.cohort)!) : user.cohort) : '';

  const renderAccountFooter = (onNavigate?: () => void) => (
    <div className='space-y-3'>
      <button
        type='button'
        data-testid='sidebar-feedback-trigger'
        onClick={() => {
          onNavigate?.();
          openFeedback();
        }}
        className='border-border/75 bg-secondary/45 text-foreground hover:bg-secondary/80 flex min-h-9 w-full items-center gap-2 rounded-lg border px-3 py-2 text-left text-xs font-medium transition-colors'
      >
        <MessageSquareWarning className='text-primary size-4 shrink-0' aria-hidden='true' />
        <span className='truncate'>{t('portal.feedback.navTrigger')}</span>
      </button>

      <div className='border-border/60 space-y-2 border-t pt-4'>
        <div className='px-2'>
          <div className='flex items-center gap-2'>
            <span className='text-foreground truncate text-sm font-medium'>{displayName}</span>
            {cohortDisplay &&
              (user?.accessMode === 'portal' && !user?.isOwner ? (
                <Link
                  to='/portal/profile'
                  onClick={onNavigate}
                  title={t('portal.labGroupSwitchHint')}
                  data-testid='sidebar-lab-group-link'
                  className='bg-secondary text-secondary-foreground hover:bg-secondary/80 shrink-0 rounded-full px-2 py-0.5 text-[11px] font-medium transition-colors'
                >
                  {cohortDisplay}
                </Link>
              ) : (
                <span className='bg-secondary text-secondary-foreground shrink-0 rounded-full px-2 py-0.5 text-[11px] font-medium'>
                  {cohortDisplay}
                </span>
              ))}
          </div>
          {user?.email && <p className='text-muted-foreground truncate text-xs'>{user.email}</p>}
        </div>
        <div className='space-y-0.5'>
          <Link
            to='/portal/profile'
            onClick={onNavigate}
            className='text-muted-foreground hover:bg-secondary/60 hover:text-foreground flex min-h-9 items-center gap-2 rounded-lg px-2.5 text-sm transition-colors'
          >
            <UserIcon className='size-4 shrink-0' aria-hidden='true' />
            <span>{t('portal.profile')}</span>
          </Link>
          <button
            type='button'
            onClick={() => {
              onNavigate?.();
              signOut();
            }}
            className='text-muted-foreground hover:bg-secondary/60 hover:text-foreground flex min-h-9 w-full items-center gap-2 rounded-lg px-2.5 text-left text-sm transition-colors'
          >
            <LogOut className='size-4 shrink-0' aria-hidden='true' />
            <span>{t('sidebar.userMenu.logOut')}</span>
          </button>
        </div>
      </div>
    </div>
  );

  return (
    <TooltipProvider delayDuration={150}>
      <div className='bg-background text-foreground flex min-h-[100dvh] flex-col'>
        {/* Top Bar */}
        <header className='border-border/60 bg-background/95 sticky top-0 z-30 flex h-14 shrink-0 items-center justify-between border-b px-4 backdrop-blur-sm md:px-6'>
          <div className='flex min-w-0 items-center gap-3'>
            <Button
              type='button'
              variant='ghost'
              size='icon'
              className='size-10 md:hidden'
              aria-label={t('common.buttons.openMenu')}
              onClick={() => setMobileMenuOpen(true)}
            >
              <Menu className='size-5' aria-hidden='true' />
            </Button>

            <Link to='/portal' className='flex items-center gap-2.5 text-sm font-semibold'>
              <PortalBrandMark customLogoUrl={systemStatus?.brandLogo} />
              <span className='truncate'>{brandName}</span>
            </Link>

            {!isAdminUsageRoute && groups.data && groups.data.groups.length > 1 && (
              <>
                <span className='bg-border hidden h-4 w-px sm:inline-block' aria-hidden='true' />
                <label className='sr-only' htmlFor='portal-group'>
                  {t('portal.group')}
                </label>
                <select
                  id='portal-group'
                  className='bg-background border-border min-w-0 max-w-28 truncate rounded-md border px-2 py-1.5 text-xs font-medium sm:max-w-44 md:max-w-56 md:px-2.5 md:text-sm'
                  value={selected ?? ''}
                  onChange={(e) => setSelected(Number(e.target.value))}
                >
                  {groups.data.groups.map((g) => (
                    <option key={g.id} value={g.id}>
                      {g.name}
                      {!g.member ? ` (${t('portal.historyOnly')})` : ''}
                    </option>
                  ))}
                </select>
              </>
            )}

            {!isAdminUsageRoute && groups.data && groups.data.groups.length === 1 && group && (
              <span className='bg-secondary text-secondary-foreground hidden rounded-full px-2.5 py-0.5 text-xs font-medium sm:inline-flex'>
                {group.name}
              </span>
            )}
          </div>

          <div className='flex shrink-0 items-center gap-1'>
            {consolePath && (
              <Button asChild variant='ghost' size='sm' className='hidden md:inline-flex'>
                <Link to={consolePath}>{t('portal.console')}</Link>
              </Button>
            )}
            <LanguageSwitch />
            <ThemeSwitch />
          </div>
        </header>

        {/* Body Shell: Sticky Viewport-Pinned Left Desktop Rail + Open Editorial Main Canvas */}
        <div className='mx-auto flex w-full max-w-[1360px] flex-1'>
          <aside className='border-border/60 sticky top-14 hidden h-[calc(100dvh-3.5rem)] w-56 shrink-0 flex-col justify-between overflow-y-auto border-r px-3 py-6 md:flex'>
            {renderNavLinks()}
            {renderAccountFooter()}
          </aside>

          {/* Accessible Mobile Navigation Sheet (unmounted when closed -> zero offscreen focus trap) */}
          <Sheet open={mobileMenuOpen} onOpenChange={setMobileMenuOpen}>
            <SheetContent side='left' className='bg-background flex w-72 flex-col justify-between p-5'>
              <div className='space-y-5'>
                <SheetHeader className='p-0 text-left'>
                  <SheetTitle className='text-base font-semibold'>{brandName}</SheetTitle>
                  <SheetDescription className='sr-only'>{t('portal.title')}</SheetDescription>
                </SheetHeader>
                {renderNavLinks(() => setMobileMenuOpen(false))}
                {consolePath && !showAdminUsageNav && (
                  <Link
                    to={consolePath}
                    onClick={() => setMobileMenuOpen(false)}
                    className='text-muted-foreground hover:text-foreground block px-3 py-2 text-sm'
                  >
                    {t('portal.console')}
                  </Link>
                )}
              </div>
              {renderAccountFooter(() => setMobileMenuOpen(false))}
            </SheetContent>
          </Sheet>

          <main id='main-content' className='min-w-0 flex-1 px-4 py-7 sm:px-8 md:px-10 md:py-9'>
            <div className={cn('mx-auto', isAdminUsageRoute ? 'max-w-5xl' : 'max-w-4xl')}>
              {groups.isLoading ? (
                <div className='space-y-5'>
                  <Skeleton className='h-9 w-64' />
                  <Skeleton className='h-44 w-full' />
                  <Skeleton className='h-56 w-full' />
                </div>
              ) : groups.error ? (
                <PortalError error={groups.error} retry={() => void groups.refetch()} />
              ) : (
                <GroupContext.Provider value={group}>
                  <div key={pathname.startsWith('/portal/profile') || isAdminUsageRoute ? 'profile' : (selected ?? 'none')}>
                    {children || <Outlet />}
                  </div>
                </GroupContext.Provider>
              )}
            </div>
          </main>
        </div>
      </div>
    </TooltipProvider>
  );
}
