import { useEffect } from 'react';
import { QueryClient } from '@tanstack/react-query';
import { createRootRouteWithContext, Outlet } from '@tanstack/react-router';
import { Toaster } from '@/components/ui/sonner';
import { CommandMenu } from '@/components/command-menu';
import { InitializationGuard } from '@/components/initialization-guard';
import { NavigationProgress } from '@/components/navigation-progress';
import { useSystemStatus } from '@/features/auth/data/initialization';
import GeneralError from '@/features/errors/general-error';
import NotFoundError from '@/features/errors/not-found-error';

function DocumentTitleSync() {
  const { data: systemStatus } = useSystemStatus();

  useEffect(() => {
    document.title = systemStatus?.brandName?.trim() || 'AxonHub';
  }, [systemStatus?.brandName]);

  return null;
}

export const Route = createRootRouteWithContext<{
  queryClient: QueryClient;
}>()({
  component: () => {
    return (
      <>
        <DocumentTitleSync />
        <NavigationProgress />
        <InitializationGuard>
          <Outlet />
        </InitializationGuard>
        <CommandMenu />
        <Toaster duration={3000} />
        {/* {import.meta.env.MODE === 'development' && (
          <>
            <ReactQueryDevtools buttonPosition='bottom-left' />
            <TanStackRouterDevtools position='bottom-right' />
          </>
        )} */}
      </>
    );
  },
  notFoundComponent: NotFoundError,
  errorComponent: GeneralError,
});
