import { z } from 'zod';
import {
  apiKeyModelQuotaSchema,
  apiKeyQuotaSchema,
  validateModelQuotasSuperRefine,
} from './model-quota-schema';

export const formSchemaFactory = (t: (key: string) => string) =>
  z
    .object({
      name: z.string().min(1, t('apikeys.templates.templateNameRequired')),
      description: z.string().optional(),
      profile: z.object({
        name: z.string().min(1, t('apikeys.validation.profileNameRequired')),
        modelMappings: z.array(
          z.object({
            from: z.string().min(1, t('apikeys.validation.sourceModelRequired')),
            to: z.string().min(1, t('apikeys.validation.targetModelRequired')),
          })
        ),
        channelIDs: z.array(z.number()).optional().nullable(),
        channelTags: z.array(z.string()).optional().nullable(),
        channelTagsMatchMode: z.enum(['any', 'all', 'none']),
        modelIDs: z.array(z.string()).optional().nullable(),
        loadBalanceStrategy: z.string().optional().nullable(),
        quota: apiKeyQuotaSchema.optional().nullable(),
        modelQuotas: z.array(apiKeyModelQuotaSchema).optional().nullable(),
      }),
    })
    .superRefine((data, ctx) => {
      const quota = data.profile?.quota;
      if (quota) {
        const requests = quota.requests ?? undefined;
        const totalTokens = quota.totalTokens ?? undefined;
        const cost = quota.cost ?? undefined;

        if (requests == null && totalTokens == null && cost == null) {
          ctx.addIssue({
            code: z.ZodIssueCode.custom,
            message: t('apikeys.validation.quotaAtLeastOneLimit'),
            path: ['profile', 'quota'],
          });
        }

        if (quota.period.type === 'past_duration' && !quota.period.pastDuration) {
          ctx.addIssue({
            code: z.ZodIssueCode.custom,
            message: t('apikeys.validation.quotaPastDurationRequired'),
            path: ['profile', 'quota', 'period', 'pastDuration'],
          });
        }

        if (quota.period.type === 'calendar_duration' && !quota.period.calendarDuration) {
          ctx.addIssue({
            code: z.ZodIssueCode.custom,
            message: t('apikeys.validation.quotaCalendarDurationRequired'),
            path: ['profile', 'quota', 'period', 'calendarDuration'],
          });
        }
      }

      validateModelQuotasSuperRefine(data.profile?.modelQuotas, ['profile', 'modelQuotas'], ctx, t, true);
    });

export type FormValues = z.infer<ReturnType<typeof formSchemaFactory>>;
