import { z } from 'zod';

export const apiKeyQuotaModeSchema = z.enum(['enforce', 'shadow']);
export type ApiKeyQuotaMode = z.infer<typeof apiKeyQuotaModeSchema>;

export const apiKeyQuotaPeriodTypeSchema = z.enum(['all_time', 'past_duration', 'calendar_duration']);
export type ApiKeyQuotaPeriodType = z.infer<typeof apiKeyQuotaPeriodTypeSchema>;

export const apiKeyQuotaPastDurationUnitSchema = z.enum(['minute', 'hour', 'day']);
export type ApiKeyQuotaPastDurationUnit = z.infer<typeof apiKeyQuotaPastDurationUnitSchema>;

export const apiKeyQuotaCalendarDurationUnitSchema = z.enum(['day', 'week', 'month']);
export type ApiKeyQuotaCalendarDurationUnit = z.infer<typeof apiKeyQuotaCalendarDurationUnitSchema>;

const optionalNonNegativeNumberSchema = z.preprocess(
  (v) => {
    if (v === '' || v === null || v === undefined) return null;
    if (typeof v === 'string') {
      const trimmed = v.trim();
      if (trimmed === '') return null;
      const n = Number(trimmed);
      return Number.isFinite(n) ? n : v;
    }
    return v;
  },
  z.number().min(0).optional().nullable()
);

const optionalPositiveNumberSchema = z.preprocess(
  (v) => {
    if (v === '' || v === null || v === undefined) return null;
    if (typeof v === 'string') {
      const trimmed = v.trim();
      if (trimmed === '') return null;
      const n = Number(trimmed);
      return Number.isFinite(n) ? n : v;
    }
    return v;
  },
  z.number().positive().optional().nullable()
);

export const apiKeyQuotaTokenWeightsSchema = z.object({
  input: optionalNonNegativeNumberSchema,
  output: optionalNonNegativeNumberSchema,
  cacheRead: optionalNonNegativeNumberSchema,
  cacheWrite: optionalNonNegativeNumberSchema,
});
export type ApiKeyQuotaTokenWeights = z.infer<typeof apiKeyQuotaTokenWeightsSchema>;

export const apiKeyQuotaBoostSchema = z.object({
  requests: z.number().int().positive().optional().nullable(),
  totalTokens: z.number().int().positive().optional().nullable(),
  cost: optionalPositiveNumberSchema,
  expiresAt: z.string().optional().nullable(),
});
export type ApiKeyQuotaBoost = z.infer<typeof apiKeyQuotaBoostSchema>;

export const apiKeyQuotaPeriodSchema = z.object({
  type: apiKeyQuotaPeriodTypeSchema,
  pastDuration: z
    .object({
      value: z.number().int().positive(),
      unit: apiKeyQuotaPastDurationUnitSchema,
    })
    .optional()
    .nullable(),
  calendarDuration: z
    .object({
      unit: apiKeyQuotaCalendarDurationUnitSchema,
    })
    .optional()
    .nullable(),
});
export type ApiKeyQuotaPeriod = z.infer<typeof apiKeyQuotaPeriodSchema>;

export const apiKeyQuotaSchema = z.object({
  requests: z.number().int().positive().optional().nullable(),
  totalTokens: z.number().int().positive().optional().nullable(),
  cost: optionalNonNegativeNumberSchema,
  period: apiKeyQuotaPeriodSchema,
  tokenWeights: apiKeyQuotaTokenWeightsSchema.optional().nullable(),
});
export type ApiKeyQuota = z.infer<typeof apiKeyQuotaSchema>;

export const apiKeyModelQuotaSchema = z.object({
  label: z.string().optional().nullable(),
  modelIDs: z.array(z.string()),
  quota: apiKeyQuotaSchema.optional().nullable(),
  unlimited: z.boolean().optional().nullable(),
  mode: z.preprocess((v) => (v === '' ? null : v), apiKeyQuotaModeSchema.optional().nullable()),
  boost: apiKeyQuotaBoostSchema.optional().nullable(),
});
export type ApiKeyModelQuota = z.infer<typeof apiKeyModelQuotaSchema>;

export const apiKeyQuotaWindowSchema = z.object({
  start: z.coerce.date().optional().nullable(),
  end: z.coerce.date().optional().nullable(),
});
export type ApiKeyQuotaWindow = z.infer<typeof apiKeyQuotaWindowSchema>;

export const apiKeyQuotaUsageSchema = z.object({
  requestCount: z.number(),
  totalTokens: z.number(),
  totalCost: z.coerce.number(),
});
export type ApiKeyQuotaUsage = z.infer<typeof apiKeyQuotaUsageSchema>;

export const apiKeyModelQuotaUsageSchema = z.object({
  source: z.string(),
  profileName: z.string(),
  label: z.string(),
  mode: z.preprocess((v) => (v === '' || v == null ? 'enforce' : v), apiKeyQuotaModeSchema),
  modelIDs: z.array(z.string()),
  excludedModelIDs: z.array(z.string()).optional().default([]),
  quota: apiKeyQuotaSchema,
  window: apiKeyQuotaWindowSchema,
  usage: apiKeyQuotaUsageSchema,
  boostExpiresAt: z.coerce.date().optional().nullable(),
});
export type ApiKeyModelQuotaUsage = z.infer<typeof apiKeyModelQuotaUsageSchema>;

export const APIKEY_QUOTA_FIELDS = `
  requests
  totalTokens
  cost
  period {
    type
    pastDuration { value unit }
    calendarDuration { unit }
  }
  tokenWeights {
    input
    output
    cacheRead
    cacheWrite
  }
`;

export const APIKEY_MODEL_QUOTA_FIELDS = `
  label
  modelIDs
  unlimited
  mode
  quota {
    ${APIKEY_QUOTA_FIELDS}
  }
  boost {
    requests
    totalTokens
    cost
    expiresAt
  }
`;

export const APIKEY_MODEL_QUOTA_USAGE_FIELDS = `
  source
  profileName
  label
  mode
  modelIDs
  excludedModelIDs
  quota {
    ${APIKEY_QUOTA_FIELDS}
  }
  window { start end }
  usage { requestCount totalTokens totalCost }
  boostExpiresAt
`;

/**
 * Formats large integer token numbers as readable compact hints (e.g. 50000000 -> "50M").
 */
export function formatAdminCompactTokens(value: number | null | undefined): string | null {
  if (value == null || !Number.isFinite(value) || value <= 0) return null;
  const trim = (num: number, digits: number) => num.toFixed(digits).replace(/\.0+$/, '').replace(/(\.\d*[1-9])0+$/, '$1');
  if (value >= 1_000_000_000) return `${trim(value / 1_000_000_000, 2)}B`;
  if (value >= 1_000_000) return `${trim(value / 1_000_000, 2)}M`;
  if (value >= 1_000) return `${trim(value / 1_000, 1)}K`;
  return null;
}

export function validateModelQuotasSuperRefine(
  modelQuotas: ApiKeyModelQuota[] | null | undefined,
  pathPrefix: (string | number)[],
  ctx: z.RefinementCtx,
  t: (key: string) => string,
  allowUnlimited: boolean
): void {
  if (!modelQuotas?.length) return;

  const unlimitedPatterns = new Set<string>();
  const limitedPatterns = new Set<string>();

  modelQuotas.forEach((mq, idx) => {
    const base = [...pathPrefix, idx];
    const cleanedPatterns = (mq.modelIDs ?? []).map((s) => s.trim()).filter(Boolean);

    if (cleanedPatterns.length === 0) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: t('apikeys.validation.modelQuotaModelsRequired'),
        path: [...base, 'modelIDs'],
      });
    }

    for (const pat of cleanedPatterns) {
      if (pat.replace(/\*/g, '') === '') {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          message: t('apikeys.validation.modelQuotaWildcardOnlyForbidden'),
          path: [...base, 'modelIDs'],
        });
      }
    }

    const isUnlimited = Boolean(mq.unlimited);
    if (isUnlimited) {
      if (!allowUnlimited) {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          message: t('apikeys.validation.modelQuotaUnlimitedNotAllowed'),
          path: [...base, 'unlimited'],
        });
      }
      if (mq.mode === 'shadow') {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          message: t('apikeys.validation.modelQuotaUnlimitedConflict'),
          path: [...base, 'mode'],
        });
      }
      for (const pat of cleanedPatterns) {
        unlimitedPatterns.add(pat.toLowerCase());
      }
      return;
    }

    for (const pat of cleanedPatterns) {
      limitedPatterns.add(pat.toLowerCase());
    }

    const quota = mq.quota;
    if (!quota) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: t('apikeys.validation.quotaAtLeastOneLimit'),
        path: [...base, 'quota'],
      });
      return;
    }

    if (quota.requests == null && quota.totalTokens == null && quota.cost == null) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: t('apikeys.validation.quotaAtLeastOneLimit'),
        path: [...base, 'quota'],
      });
    }

    if (quota.period.type === 'past_duration' && !quota.period.pastDuration) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: t('apikeys.validation.quotaPastDurationRequired'),
        path: [...base, 'quota', 'period', 'pastDuration'],
      });
    }

    if (quota.period.type === 'calendar_duration' && !quota.period.calendarDuration) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: t('apikeys.validation.quotaCalendarDurationRequired'),
        path: [...base, 'quota', 'period', 'calendarDuration'],
      });
    }

    if (mq.boost) {
      const hasBoostValue =
        mq.boost.requests != null || mq.boost.totalTokens != null || mq.boost.cost != null;
      const hasBoostExpiry = Boolean(mq.boost.expiresAt && mq.boost.expiresAt.trim() !== '');
      if (hasBoostExpiry && !hasBoostValue) {
        ctx.addIssue({
          code: z.ZodIssueCode.custom,
          message: t('apikeys.validation.modelQuotaBoostValueRequired'),
          path: [...base, 'boost'],
        });
      }
    }
  });

  for (const pat of unlimitedPatterns) {
    if (limitedPatterns.has(pat)) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        message: t('apikeys.validation.modelQuotaUnlimitedLimitedConflict'),
        path: pathPrefix,
      });
      break;
    }
  }
}

function toNullableFiniteNumber(val: number | string | null | undefined): number | null {
  if (val === null || val === undefined || val === '') return null;
  const n = typeof val === 'number' ? val : Number(String(val).trim());
  return Number.isFinite(n) ? n : null;
}

function sanitizeTokenWeights(w: ApiKeyQuotaTokenWeights | null | undefined): ApiKeyQuotaTokenWeights | null {
  if (!w) return null;
  const input = toNullableFiniteNumber(w.input);
  const output = toNullableFiniteNumber(w.output);
  const cacheRead = toNullableFiniteNumber(w.cacheRead);
  const cacheWrite = toNullableFiniteNumber(w.cacheWrite);
  if (input == null && output == null && cacheRead == null && cacheWrite == null) {
    return null;
  }
  return { input, output, cacheRead, cacheWrite };
}

function normalizeBoostExpiresAt(raw: string | null | undefined): string | null {
  if (!raw || !raw.trim()) return null;
  const parsed = new Date(raw);
  if (Number.isNaN(parsed.getTime())) return null;
  return parsed.toISOString();
}

function sanitizeBoost(b: ApiKeyQuotaBoost | null | undefined): ApiKeyQuotaBoost | null {
  if (!b) return null;
  const requests = toNullableFiniteNumber(b.requests);
  const totalTokens = toNullableFiniteNumber(b.totalTokens);
  const cost = toNullableFiniteNumber(b.cost);
  if (requests == null && totalTokens == null && cost == null) {
    return null;
  }
  return {
    requests,
    totalTokens,
    cost,
    expiresAt: normalizeBoostExpiresAt(b.expiresAt),
  };
}

/**
 * Normalizes per-model quota inputs before sending GraphQL mutations so empty
 * boost/tokenWeights collapse cleanly to null and unlimited exemptions never
 * carry conflicting quota/boost/shadow fields.
 */
export function sanitizeModelQuotasForSubmit(
  modelQuotas: ApiKeyModelQuota[] | null | undefined,
  allowUnlimited: boolean
): ApiKeyModelQuota[] | null {
  if (!modelQuotas?.length) return null;

  return modelQuotas.map((mq) => {
    const cleanedModelIDs = (mq.modelIDs ?? []).map((s) => s.trim()).filter(Boolean);
    const label = (mq.label ?? '').trim();
    const isUnlimited = allowUnlimited && Boolean(mq.unlimited);

    if (isUnlimited) {
      return {
        label,
        modelIDs: cleanedModelIDs,
        unlimited: true,
        mode: 'enforce',
        quota: null,
        boost: null,
      };
    }

    const q = mq.quota;
    const sanitizedQuota: ApiKeyQuota | null = q
      ? {
          requests: toNullableFiniteNumber(q.requests),
          totalTokens: toNullableFiniteNumber(q.totalTokens),
          cost: toNullableFiniteNumber(q.cost),
          period: {
            type: q.period.type,
            pastDuration: q.period.type === 'past_duration' ? (q.period.pastDuration ?? { value: 1, unit: 'day' }) : null,
            calendarDuration:
              q.period.type === 'calendar_duration' ? (q.period.calendarDuration ?? { unit: 'week' }) : null,
          },
          tokenWeights: sanitizeTokenWeights(q.tokenWeights),
        }
      : null;

    return {
      label,
      modelIDs: cleanedModelIDs,
      ...(allowUnlimited ? { unlimited: false } : {}),
      mode: mq.mode ?? 'enforce',
      quota: sanitizedQuota,
      boost: sanitizeBoost(mq.boost),
    };
  });
}
