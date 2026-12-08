import { useState } from 'react';
import { useFieldArray, type Control, type UseFormSetValue, type UseFormWatch } from 'react-hook-form';
import { IconChevronDown, IconChevronUp, IconPlus, IconTrash } from '@tabler/icons-react';
import { format, type Locale } from 'date-fns';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { FormControl, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { TagsAutocompleteInput } from '@/components/ui/tags-autocomplete-input';
import {
  formatAdminCompactTokens,
  type ApiKeyModelQuota,
  type ApiKeyModelQuotaUsage,
  type ApiKeyQuotaPeriod,
} from '@/features/apikeys/data/model-quota-schema';

interface ModelQuotasEditorProps {
  control: Control<any>;
  watch: UseFormWatch<any>;
  setValue: UseFormSetValue<any>;
  name: string;
  allowUnlimited?: boolean;
  availableModels?: string[];
  portalContainer?: HTMLElement | null;
}

function createDefaultModelQuota(allowUnlimited: boolean): ApiKeyModelQuota {
  return {
    label: '',
    modelIDs: [],
    ...(allowUnlimited ? { unlimited: false } : {}),
    mode: 'enforce',
    quota: {
      requests: null,
      totalTokens: null,
      cost: null,
      period: {
        type: 'calendar_duration',
        pastDuration: null,
        calendarDuration: { unit: 'week' },
      },
      tokenWeights: null,
    },
    boost: null,
  };
}

function toDatetimeLocalValue(iso: string | null | undefined): string {
  if (!iso) return '';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function hasAdvancedConfig(rule: ApiKeyModelQuota | undefined): boolean {
  if (!rule) return false;
  const b = rule.boost;
  if (b && (b.requests != null || b.totalTokens != null || b.cost != null || (b.expiresAt && b.expiresAt.trim() !== ''))) {
    return true;
  }
  const w = rule.quota?.tokenWeights;
  if (w && (w.input != null || w.output != null || w.cacheRead != null || w.cacheWrite != null)) {
    return true;
  }
  return false;
}

function parseNullableNumber(raw: string): number | null {
  if (raw.trim() === '') return null;
  const parsed = Number(raw);
  return Number.isFinite(parsed) ? parsed : null;
}

function parseDecimalInput(raw: string): string | null {
  return raw.trim() === '' ? null : raw;
}

function normalizeDecimalOnBlur(val: unknown): number | string | null {
  if (val === null || val === undefined || val === '') return null;
  if (typeof val === 'number') return Number.isFinite(val) ? val : null;
  if (typeof val === 'string') {
    const trimmed = val.trim();
    if (trimmed === '') return null;
    const parsed = Number(trimmed);
    return Number.isFinite(parsed) ? parsed : val;
  }
  return null;
}

function numberInputValue(val: unknown): string | number {
  if (typeof val === 'number' && Number.isFinite(val)) return val;
  if (typeof val === 'string') return val;
  return '';
}

interface ModelQuotaRuleCardProps {
  control: Control<any>;
  watch: UseFormWatch<any>;
  setValue: UseFormSetValue<any>;
  basePath: string;
  index: number;
  allowUnlimited: boolean;
  availableModels: string[];
  portalContainer?: HTMLElement | null;
  onRemove: () => void;
}

function ModelQuotaRuleCard({
  control,
  watch,
  setValue,
  basePath,
  index,
  allowUnlimited,
  availableModels,
  portalContainer,
  onRemove,
}: ModelQuotaRuleCardProps) {
  const { t } = useTranslation();
  const rule = watch(basePath) as ApiKeyModelQuota | undefined;
  const [advancedOpen, setAdvancedOpen] = useState(() => hasAdvancedConfig(rule));

  const isUnlimited = allowUnlimited && Boolean(rule?.unlimited);
  const periodType = rule?.quota?.period?.type ?? 'calendar_duration';
  const tokenHint = formatAdminCompactTokens(rule?.quota?.totalTokens);
  const boostTokenHint = formatAdminCompactTokens(rule?.boost?.totalTokens);
  const advancedConfigured = hasAdvancedConfig(rule);

  const handleToggleUnlimited = (checked: boolean) => {
    setValue(`${basePath}.unlimited`, checked, { shouldDirty: true, shouldValidate: true });
    if (checked) {
      setValue(`${basePath}.quota`, null, { shouldDirty: true, shouldValidate: true });
      setValue(`${basePath}.boost`, null, { shouldDirty: true, shouldValidate: true });
      setValue(`${basePath}.mode`, 'enforce', { shouldDirty: true, shouldValidate: true });
      setAdvancedOpen(false);
    } else {
      setValue(
        `${basePath}.quota`,
        {
          requests: null,
          totalTokens: null,
          cost: null,
          period: {
            type: 'calendar_duration',
            pastDuration: null,
            calendarDuration: { unit: 'week' },
          },
          tokenWeights: null,
        },
        { shouldDirty: true, shouldValidate: true }
      );
      setValue(`${basePath}.mode`, 'enforce', { shouldDirty: true, shouldValidate: true });
    }
  };

  return (
    <div
      data-testid={`model-quota-rule-${index}`}
      className='border-border/80 bg-muted/20 space-y-3.5 rounded-lg border p-3.5'
    >
      {/* Row 1: Label, Execution Mode, Optional Unlimited Switch, Delete */}
      <div className='flex flex-wrap items-end gap-3'>
        <FormField
          control={control}
          name={`${basePath}.label`}
          render={({ field }) => (
            <FormItem className='min-w-[160px] flex-1'>
              <FormLabel className='text-xs'>{t('apikeys.modelQuotas.ruleLabel')}</FormLabel>
              <FormControl>
                <Input
                  value={field.value ?? ''}
                  onChange={field.onChange}
                  placeholder={t('apikeys.modelQuotas.ruleLabelPlaceholder')}
                  className='bg-background h-9 text-sm'
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        <FormField
          control={control}
          name={`${basePath}.mode`}
          render={({ field }) => (
            <FormItem className='w-[140px] shrink-0'>
              <FormLabel className='text-xs'>{t('apikeys.modelQuotas.modeLabel')}</FormLabel>
              <FormControl>
                <Select
                  value={field.value || 'enforce'}
                  onValueChange={field.onChange}
                  disabled={isUnlimited}
                >
                  <SelectTrigger className='bg-background h-9'>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value='enforce'>{t('apikeys.modelQuotas.modeEnforce')}</SelectItem>
                    <SelectItem value='shadow'>{t('apikeys.modelQuotas.modeShadow')}</SelectItem>
                  </SelectContent>
                </Select>
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />

        {allowUnlimited && (
          <div className='flex h-9 shrink-0 items-center gap-2 rounded-md border border-transparent px-1'>
            <Switch
              id={`unlimited-switch-${basePath}`}
              checked={isUnlimited}
              onCheckedChange={handleToggleUnlimited}
            />
            <label
              htmlFor={`unlimited-switch-${basePath}`}
              className='text-foreground cursor-pointer text-xs font-medium select-none'
            >
              {t('apikeys.modelQuotas.unlimitedLabel')}
            </label>
          </div>
        )}

        <Button
          type='button'
          variant='ghost'
          size='icon'
          onClick={onRemove}
          aria-label={t('apikeys.modelQuotas.removeRule')}
          className='text-muted-foreground hover:text-destructive h-9 w-9 shrink-0'
        >
          <IconTrash className='h-4 w-4' />
        </Button>
      </div>

      {/* Row 2: Model IDs / Glob Patterns */}
      <FormField
        control={control}
        name={`${basePath}.modelIDs`}
        render={({ field }) => (
          <FormItem>
            <FormLabel className='text-xs'>{t('apikeys.modelQuotas.modelsLabel')}</FormLabel>
            <FormControl>
              <TagsAutocompleteInput
                value={field.value || []}
                onChange={field.onChange}
                placeholder={t('apikeys.modelQuotas.modelsPlaceholder')}
                suggestions={availableModels}
                portalContainer={portalContainer}
                className='bg-background h-auto min-h-9 py-1'
              />
            </FormControl>
            <p className='text-muted-foreground text-[11px]'>{t('apikeys.modelQuotas.modelsHint')}</p>
            <FormMessage />
          </FormItem>
        )}
      />

      {/* Row 3: Either Unlimited Exemption Notice OR Quota Period + Limits + Collapsible Advanced */}
      {isUnlimited ? (
        <div className='bg-secondary/60 text-muted-foreground rounded-md px-3 py-2 text-xs'>
          {t('apikeys.modelQuotas.unlimitedExemptionNote')}
        </div>
      ) : (
        <div className='space-y-3.5'>
          {/* Period */}
          <div className='grid gap-3 sm:grid-cols-3'>
            <FormField
              control={control}
              name={`${basePath}.quota.period.type`}
              render={({ field }) => (
                <FormItem>
                  <FormLabel className='text-xs'>{t('apikeys.profiles.quotaPeriodType')}</FormLabel>
                  <FormControl>
                    <Select
                      value={field.value || 'calendar_duration'}
                      onValueChange={(value) => {
                        field.onChange(value);
                        if (value === 'past_duration') {
                          setValue(`${basePath}.quota.period.pastDuration`, { value: 7, unit: 'day' });
                          setValue(`${basePath}.quota.period.calendarDuration`, null);
                        } else if (value === 'calendar_duration') {
                          setValue(`${basePath}.quota.period.calendarDuration`, { unit: 'week' });
                          setValue(`${basePath}.quota.period.pastDuration`, null);
                        } else {
                          setValue(`${basePath}.quota.period.pastDuration`, null);
                          setValue(`${basePath}.quota.period.calendarDuration`, null);
                        }
                      }}
                    >
                      <SelectTrigger className='bg-background h-9'>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value='calendar_duration'>{t('apikeys.profiles.quotaPeriodCalendarDuration')}</SelectItem>
                        <SelectItem value='past_duration'>{t('apikeys.profiles.quotaPeriodPastDuration')}</SelectItem>
                        <SelectItem value='all_time'>{t('apikeys.profiles.quotaPeriodAllTime')}</SelectItem>
                      </SelectContent>
                    </Select>
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />

            {periodType === 'calendar_duration' && (
              <FormField
                control={control}
                name={`${basePath}.quota.period.calendarDuration.unit`}
                render={({ field }) => (
                  <FormItem>
                    <FormLabel className='text-xs'>{t('apikeys.profiles.quotaCalendarDurationUnit')}</FormLabel>
                    <FormControl>
                      <Select value={field.value || 'week'} onValueChange={field.onChange}>
                        <SelectTrigger className='bg-background h-9'>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value='day'>{t('apikeys.profiles.quotaUnitDay')}</SelectItem>
                          <SelectItem value='week'>{t('apikeys.profiles.quotaUnitWeek')}</SelectItem>
                          <SelectItem value='month'>{t('apikeys.profiles.quotaUnitMonth')}</SelectItem>
                        </SelectContent>
                      </Select>
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />
            )}

            {periodType === 'past_duration' && (
              <>
                <FormField
                  control={control}
                  name={`${basePath}.quota.period.pastDuration.value`}
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel className='text-xs'>{t('apikeys.profiles.quotaPastDurationValue')}</FormLabel>
                      <FormControl>
                        <Input
                          type='number'
                          min={1}
                          value={numberInputValue(field.value)}
                          onChange={(e) => field.onChange(parseNullableNumber(e.target.value))}
                          className='bg-background h-9'
                        />
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />
                <FormField
                  control={control}
                  name={`${basePath}.quota.period.pastDuration.unit`}
                  render={({ field }) => (
                    <FormItem>
                      <FormLabel className='text-xs'>{t('apikeys.profiles.quotaPastDurationUnit')}</FormLabel>
                      <FormControl>
                        <Select value={field.value || 'day'} onValueChange={field.onChange}>
                          <SelectTrigger className='bg-background h-9'>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectItem value='minute'>{t('apikeys.profiles.quotaUnitMinute')}</SelectItem>
                            <SelectItem value='hour'>{t('apikeys.profiles.quotaUnitHour')}</SelectItem>
                            <SelectItem value='day'>{t('apikeys.profiles.quotaUnitDay')}</SelectItem>
                          </SelectContent>
                        </Select>
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  )}
                />
              </>
            )}
          </div>

          {/* Limits */}
          <div className='grid gap-3 sm:grid-cols-3'>
            <FormField
              control={control}
              name={`${basePath}.quota.totalTokens`}
              render={({ field }) => (
                <FormItem>
                  <div className='flex items-center justify-between gap-2'>
                    <FormLabel className='text-xs'>{t('apikeys.profiles.quotaTotalTokens')}</FormLabel>
                    {tokenHint && (
                      <span className='text-primary font-mono text-[11px] font-medium tabular-nums'>
                        ≈ {tokenHint}
                      </span>
                    )}
                  </div>
                  <FormControl>
                    <Input
                      type='number'
                      min={1}
                      value={numberInputValue(field.value)}
                      onChange={(e) => field.onChange(parseNullableNumber(e.target.value))}
                      placeholder='50000000'
                      className='bg-background h-9 font-mono tabular-nums'
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />

            <FormField
              control={control}
              name={`${basePath}.quota.requests`}
              render={({ field }) => (
                <FormItem>
                  <FormLabel className='text-xs'>{t('apikeys.profiles.quotaRequests')}</FormLabel>
                  <FormControl>
                    <Input
                      type='number'
                      min={1}
                      value={numberInputValue(field.value)}
                      onChange={(e) => field.onChange(parseNullableNumber(e.target.value))}
                      placeholder={t('apikeys.profiles.quotaRequestsPlaceholder')}
                      className='bg-background h-9 font-mono tabular-nums'
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />

            <FormField
              control={control}
              name={`${basePath}.quota.cost`}
              render={({ field }) => (
                <FormItem>
                  <FormLabel className='text-xs'>{t('apikeys.modelQuotas.costLimit')}</FormLabel>
                  <FormControl>
                    <Input
                      type='text'
                      inputMode='decimal'
                      value={numberInputValue(field.value)}
                      onChange={(e) => field.onChange(parseDecimalInput(e.target.value))}
                      onBlur={() => {
                        field.onChange(normalizeDecimalOnBlur(field.value));
                        field.onBlur();
                      }}
                      placeholder={t('apikeys.profiles.quotaCostPlaceholder')}
                      className='bg-background h-9 font-mono tabular-nums'
                    />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          </div>

          <FormField
            control={control}
            name={`${basePath}.quota`}
            render={() => <FormMessage />}
          />

          {/* Collapsible Advanced: Boost + Token Weights */}
          <div className='border-border/60 border-t pt-2.5'>
            <button
              type='button'
              onClick={() => setAdvancedOpen((prev) => !prev)}
              aria-expanded={advancedOpen}
              className='text-muted-foreground hover:text-foreground flex w-full items-center justify-between text-xs font-medium transition-colors'
            >
              <span className='inline-flex items-center gap-2'>
                <span>{t('apikeys.modelQuotas.advancedToggle')}</span>
                {advancedConfigured && (
                  <Badge variant='secondary' className='px-1.5 py-0 text-[10px] font-normal'>
                    {t('apikeys.modelQuotas.advancedConfigured')}
                  </Badge>
                )}
              </span>
              {advancedOpen ? <IconChevronUp className='h-3.5 w-3.5' /> : <IconChevronDown className='h-3.5 w-3.5' />}
            </button>

            {advancedOpen && (
              <div className='mt-3 space-y-4'>
                {/* Temporary Boost */}
                <div className='space-y-2'>
                  <div className='text-foreground text-xs font-medium'>{t('apikeys.modelQuotas.boostTitle')}</div>
                  <div className='grid gap-3 sm:grid-cols-2'>
                    <FormField
                      control={control}
                      name={`${basePath}.boost.totalTokens`}
                      render={({ field }) => (
                        <FormItem>
                          <div className='flex items-center justify-between gap-1'>
                            <FormLabel className='text-[11px]'>{t('apikeys.modelQuotas.boostTokens')}</FormLabel>
                            {boostTokenHint && (
                              <span className='text-primary font-mono text-[10px] tabular-nums'>+{boostTokenHint}</span>
                            )}
                          </div>
                          <FormControl>
                            <Input
                              type='number'
                              min={1}
                              value={numberInputValue(field.value)}
                              onChange={(e) => field.onChange(parseNullableNumber(e.target.value))}
                              placeholder='20000000'
                              className='bg-background h-8 font-mono text-xs tabular-nums'
                            />
                          </FormControl>
                          <FormMessage />
                        </FormItem>
                      )}
                    />
                    <FormField
                      control={control}
                      name={`${basePath}.boost.requests`}
                      render={({ field }) => (
                        <FormItem>
                          <FormLabel className='text-[11px]'>{t('apikeys.modelQuotas.boostRequests')}</FormLabel>
                          <FormControl>
                            <Input
                              type='number'
                              min={1}
                              value={numberInputValue(field.value)}
                              onChange={(e) => field.onChange(parseNullableNumber(e.target.value))}
                              placeholder='500'
                              className='bg-background h-8 font-mono text-xs tabular-nums'
                            />
                          </FormControl>
                          <FormMessage />
                        </FormItem>
                      )}
                    />
                    <FormField
                      control={control}
                      name={`${basePath}.boost.cost`}
                      render={({ field }) => (
                        <FormItem>
                          <FormLabel className='text-[11px]'>{t('apikeys.modelQuotas.boostCost')}</FormLabel>
                          <FormControl>
                            <Input
                              type='text'
                              inputMode='decimal'
                              value={numberInputValue(field.value)}
                              onChange={(e) => field.onChange(parseDecimalInput(e.target.value))}
                              onBlur={() => {
                                field.onChange(normalizeDecimalOnBlur(field.value));
                                field.onBlur();
                              }}
                              placeholder='5'
                              className='bg-background h-8 font-mono text-xs tabular-nums'
                            />
                          </FormControl>
                          <FormMessage />
                        </FormItem>
                      )}
                    />
                    <FormField
                      control={control}
                      name={`${basePath}.boost.expiresAt`}
                      render={({ field }) => (
                        <FormItem>
                          <FormLabel className='text-[11px]'>{t('apikeys.modelQuotas.boostExpiresAt')}</FormLabel>
                          <FormControl>
                            <Input
                              type='datetime-local'
                              value={toDatetimeLocalValue(field.value)}
                              onChange={(e) => {
                                const v = e.target.value;
                                if (!v) {
                                  field.onChange(null);
                                  return;
                                }
                                const parsed = new Date(v);
                                field.onChange(Number.isNaN(parsed.getTime()) ? null : parsed.toISOString());
                              }}
                              className='bg-background h-8 font-mono text-xs tabular-nums'
                            />
                          </FormControl>
                          <FormMessage />
                        </FormItem>
                      )}
                    />
                  </div>
                  <FormField control={control} name={`${basePath}.boost`} render={() => <FormMessage />} />
                </div>

                {/* Token Weights */}
                <div className='space-y-2'>
                  <div className='flex items-baseline justify-between gap-2'>
                    <span className='text-foreground text-xs font-medium'>{t('apikeys.modelQuotas.tokenWeightsTitle')}</span>
                    <span className='text-muted-foreground text-[11px]'>{t('apikeys.modelQuotas.tokenWeightsHint')}</span>
                  </div>
                  <div className='grid gap-3 grid-cols-2 sm:grid-cols-4'>
                    {(
                      [
                        ['input', 'apikeys.modelQuotas.weightInput'],
                        ['output', 'apikeys.modelQuotas.weightOutput'],
                        ['cacheRead', 'apikeys.modelQuotas.weightCacheRead'],
                        ['cacheWrite', 'apikeys.modelQuotas.weightCacheWrite'],
                      ] as const
                    ).map(([key, labelKey]) => (
                      <FormField
                        key={key}
                        control={control}
                        name={`${basePath}.quota.tokenWeights.${key}`}
                        render={({ field }) => (
                          <FormItem>
                            <FormLabel className='text-[11px]'>{t(labelKey)}</FormLabel>
                            <FormControl>
                              <Input
                                type='text'
                                inputMode='decimal'
                                value={numberInputValue(field.value)}
                                onChange={(e) => field.onChange(parseDecimalInput(e.target.value))}
                                onBlur={() => {
                                  field.onChange(normalizeDecimalOnBlur(field.value));
                                  field.onBlur();
                                }}
                                placeholder='1.0'
                                className='bg-background h-8 font-mono text-xs tabular-nums'
                              />
                            </FormControl>
                            <FormMessage />
                          </FormItem>
                        )}
                      />
                    ))}
                  </div>
                </div>
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

export function ModelQuotasEditor({
  control,
  watch,
  setValue,
  name,
  allowUnlimited = false,
  availableModels = [],
  portalContainer,
}: ModelQuotasEditorProps) {
  const { t } = useTranslation();
  const { fields, append, remove } = useFieldArray({
    control,
    name,
  });

  return (
    <div data-testid='model-quotas-editor' className='space-y-3'>
      <div className='flex items-start justify-between gap-3'>
        <div>
          <h4 className='text-sm font-medium'>{t('apikeys.modelQuotas.title')}</h4>
          <p className='text-muted-foreground mt-1 text-xs'>
            {t(allowUnlimited ? 'apikeys.modelQuotas.apiKeyDescription' : 'apikeys.modelQuotas.projectDescription')}
          </p>
        </div>
        <Button
          type='button'
          variant='outline'
          size='sm'
          onClick={() => append(createDefaultModelQuota(allowUnlimited))}
          className='shrink-0 gap-1.5'
        >
          <IconPlus className='h-3.5 w-3.5' />
          {t('apikeys.modelQuotas.addRule')}
        </Button>
      </div>

      <FormField control={control} name={name} render={() => <FormMessage />} />

      {fields.length === 0 ? (
        <p className='text-muted-foreground py-2 text-xs'>{t('apikeys.modelQuotas.empty')}</p>
      ) : (
        <div className='space-y-3'>
          {fields.map((field, index) => (
            <ModelQuotaRuleCard
              key={field.id}
              control={control}
              watch={watch}
              setValue={setValue}
              basePath={`${name}.${index}`}
              index={index}
              allowUnlimited={allowUnlimited}
              availableModels={availableModels}
              portalContainer={portalContainer}
              onRemove={() => remove(index)}
            />
          ))}
        </div>
      )}
    </div>
  );
}

function formatAdminPeriodShort(period: ApiKeyQuotaPeriod, t: (key: string) => string): string {
  const unitLabel = (unit: string) => {
    switch (unit) {
      case 'minute':
        return t('apikeys.profiles.quotaUnitMinute');
      case 'hour':
        return t('apikeys.profiles.quotaUnitHour');
      case 'day':
        return t('apikeys.profiles.quotaUnitDay');
      case 'week':
        return t('apikeys.profiles.quotaUnitWeek');
      case 'month':
        return t('apikeys.profiles.quotaUnitMonth');
      default:
        return unit;
    }
  };
  if (period.type === 'all_time') return t('apikeys.profiles.quotaPeriodAllTime');
  if (period.type === 'past_duration' && period.pastDuration) {
    return `${period.pastDuration.value} ${unitLabel(period.pastDuration.unit)}`;
  }
  if (period.type === 'calendar_duration' && period.calendarDuration) {
    return `${t('apikeys.profiles.quotaPeriodCalendarDuration')} · ${unitLabel(period.calendarDuration.unit)}`;
  }
  return period.type;
}

export function ModelQuotaUsagesSummary({
  usages,
  locale,
}: {
  usages: ApiKeyModelQuotaUsage[];
  locale: Locale;
}) {
  const { t } = useTranslation();
  if (!usages.length) return null;

  return (
    <div data-testid='model-quota-usages-summary' className='space-y-2.5 rounded-md border p-3'>
      <div className='text-xs font-medium'>{t('apikeys.modelQuotas.usageSummaryTitle')}</div>
      <div className='divide-border/60 divide-y'>
        {usages.map((u, idx) => {
          const tokenRatio =
            u.quota.totalTokens && u.quota.totalTokens > 0 ? u.usage.totalTokens / u.quota.totalTokens : null;
          const reqRatio = u.quota.requests && u.quota.requests > 0 ? u.usage.requestCount / u.quota.requests : null;
          const costRatio = u.quota.cost != null && u.quota.cost > 0 ? u.usage.totalCost / u.quota.cost : null;
          const maxRatio = Math.max(tokenRatio ?? 0, reqRatio ?? 0, costRatio ?? 0);
          const isExhausted = maxRatio >= 1;
          const isWarning = !isExhausted && maxRatio >= 0.8;

          return (
            <div key={`${u.source}-${u.profileName}-${u.label}-${idx}`} className='space-y-1.5 py-2 first:pt-0 last:pb-0'>
              <div className='flex flex-wrap items-center justify-between gap-2'>
                <div className='flex min-w-0 flex-wrap items-center gap-1.5'>
                  <span className='text-foreground text-xs font-medium'>
                    {u.label || u.modelIDs.join(', ')}
                  </span>
                  <Badge variant='outline' className='px-1.5 py-0 text-[10px] font-normal'>
                    {u.source === 'project'
                      ? t('apikeys.modelQuotas.sourceProject')
                      : t('apikeys.modelQuotas.sourceApiKey')}
                  </Badge>
                  {u.mode === 'shadow' && (
                    <Badge variant='secondary' className='px-1.5 py-0 text-[10px] font-normal'>
                      {t('apikeys.modelQuotas.modeShadow')}
                    </Badge>
                  )}
                  <span className='text-muted-foreground font-mono text-[11px]'>{u.modelIDs.join(', ')}</span>
                </div>
                <span className='text-muted-foreground text-[11px]'>{formatAdminPeriodShort(u.quota.period, t)}</span>
              </div>

              <div className='grid gap-2 text-xs sm:grid-cols-3'>
                {u.quota.totalTokens != null && (
                  <div className='space-y-1'>
                    <div className='flex items-baseline justify-between font-mono tabular-nums'>
                      <span className={cn(isExhausted ? 'text-destructive font-semibold' : isWarning ? 'text-amber-700 dark:text-amber-300' : 'text-foreground')}>
                        {formatAdminCompactTokens(u.usage.totalTokens) ?? u.usage.totalTokens.toLocaleString()} /{' '}
                        {formatAdminCompactTokens(u.quota.totalTokens) ?? u.quota.totalTokens.toLocaleString()}
                      </span>
                      <span className='text-muted-foreground text-[10px]'>
                        {Math.round((tokenRatio ?? 0) * 100)}%
                      </span>
                    </div>
                    <div className='bg-muted h-1.5 overflow-hidden rounded-full'>
                      <div
                        className={cn(
                          'h-full rounded-full',
                          (tokenRatio ?? 0) >= 1
                            ? 'bg-destructive'
                            : (tokenRatio ?? 0) >= 0.8
                              ? 'bg-amber-500'
                              : 'bg-emerald-600'
                        )}
                        style={{ width: `${Math.min(100, Math.max(0, (tokenRatio ?? 0) * 100))}%` }}
                      />
                    </div>
                  </div>
                )}

                {u.quota.requests != null && (
                  <div className='space-y-1'>
                    <div className='flex items-baseline justify-between font-mono tabular-nums'>
                      <span>
                        {u.usage.requestCount.toLocaleString()} / {u.quota.requests.toLocaleString()} req
                      </span>
                      <span className='text-muted-foreground text-[10px]'>
                        {Math.round((reqRatio ?? 0) * 100)}%
                      </span>
                    </div>
                    <div className='bg-muted h-1.5 overflow-hidden rounded-full'>
                      <div
                        className={cn(
                          'h-full rounded-full',
                          (reqRatio ?? 0) >= 1
                            ? 'bg-destructive'
                            : (reqRatio ?? 0) >= 0.8
                              ? 'bg-amber-500'
                              : 'bg-emerald-600'
                        )}
                        style={{ width: `${Math.min(100, Math.max(0, (reqRatio ?? 0) * 100))}%` }}
                      />
                    </div>
                  </div>
                )}

                {u.quota.cost != null && (
                  <div className='space-y-1'>
                    <div className='flex items-baseline justify-between font-mono tabular-nums'>
                      <span>
                        {(u.usage.totalCost ?? 0).toLocaleString(undefined, { maximumFractionDigits: 4 })} /{' '}
                        {u.quota.cost}
                      </span>
                      <span className='text-muted-foreground text-[10px]'>
                        {Math.round((costRatio ?? 0) * 100)}%
                      </span>
                    </div>
                    <div className='bg-muted h-1.5 overflow-hidden rounded-full'>
                      <div
                        className={cn(
                          'h-full rounded-full',
                          (costRatio ?? 0) >= 1
                            ? 'bg-destructive'
                            : (costRatio ?? 0) >= 0.8
                              ? 'bg-amber-500'
                              : 'bg-emerald-600'
                        )}
                        style={{ width: `${Math.min(100, Math.max(0, (costRatio ?? 0) * 100))}%` }}
                      />
                    </div>
                  </div>
                )}
              </div>

              {(u.window.end || u.boostExpiresAt) && (
                <div className='text-muted-foreground flex flex-wrap gap-x-4 gap-y-0.5 text-[11px]'>
                  {u.window.end && (
                    <span>
                      {t('apikeys.modelQuotas.windowResetsAt')}: {format(u.window.end, 'yyyy-MM-dd HH:mm', { locale })}
                    </span>
                  )}
                  {u.boostExpiresAt && (
                    <span className='text-primary'>
                      {t('apikeys.modelQuotas.boostActiveUntil')}: {format(u.boostExpiresAt, 'yyyy-MM-dd HH:mm', { locale })}
                    </span>
                  )}
                </div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
