import { createFileRoute } from '@tanstack/react-router';
import PortalAdminUsage from '@/features/portal/admin-usage';

export const Route = createFileRoute('/_authenticated/portal/admin-usage')({ component: PortalAdminUsage });
