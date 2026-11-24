import { createFileRoute } from '@tanstack/react-router';
import PublicSkillsPage from '@/features/portal/public-skills';

export const Route = createFileRoute('/skills')({
  component: PublicSkillsPage,
});
