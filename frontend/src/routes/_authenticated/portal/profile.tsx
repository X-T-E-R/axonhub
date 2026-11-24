import { createFileRoute } from '@tanstack/react-router';
import PortalProfile from '@/features/portal/profile';

export const Route = createFileRoute('/_authenticated/portal/profile')({
  component: PortalProfile,
});
