import { CONTENT_QUERY, SKILLS_QUERY, type PortalContent, type PortalSkillItem, usePortalQuery } from './data';
import { SkillsCatalogueView } from './skills-catalogue';

export default function PortalSkills() {
  const skillsQuery = usePortalQuery<{ skills: PortalSkillItem[] }>('skills', SKILLS_QUERY);
  const contentQuery = usePortalQuery<{ content: PortalContent }>('content', CONTENT_QUERY);

  return (
    <SkillsCatalogueView
      skills={skillsQuery.data?.skills ?? []}
      isLoading={skillsQuery.isLoading}
      error={skillsQuery.error}
      onRetry={() => void skillsQuery.refetch()}
      hint={contentQuery.data?.content.onboarding.skillsHint}
    />
  );
}
