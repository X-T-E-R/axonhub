import { createFileRoute } from '@tanstack/react-router';
import PortalSkills from '@/features/portal/skills';

export const Route = createFileRoute('/_authenticated/portal/skills')({
  component: PortalSkills,
});
