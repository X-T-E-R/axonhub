package biz

import (
	"context"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/server/scheduler"
)

var Module = fx.Module("biz",
	fx.Provide(NewLiveStreamRegistry),
	fx.Provide(NewSystemService),
	fx.Provide(NewOutboundProxyService),
	fx.Provide(NewWebhookNotifier),
	fx.Provide(NewAuthService),
	fx.Provide(NewPortalService),
	fx.Provide(NewKikiTelemetryService),
	fx.Provide(NewChannelService),
	fx.Provide(NewManagedRequestBodyWriter),
	fx.Provide(NewForwardingObservationWriter),
	fx.Provide(NewRequestServiceWithObservationWriter),
	fx.Provide(NewUsageLogService),
	fx.Provide(NewVideoService),
	fx.Provide(NewUserService),
	fx.Provide(NewAPIKeyService),
	fx.Provide(NewProjectService),
	fx.Provide(NewRoleService),
	fx.Provide(NewThreadService),
	fx.Provide(NewTraceService),
	fx.Provide(NewDataStorageService),
	fx.Provide(NewChannelOverrideTemplateService),
	fx.Provide(NewModelService),
	fx.Provide(NewChannelProbeService),
	fx.Provide(NewPromptService),
	fx.Provide(NewPromptProtectionRuleService),
	fx.Provide(NewQuotaServiceWithObservationWriter),
	fx.Provide(NewProviderQuotaService),
	fx.Provide(NewOIDCService),
	fx.Provide(NewAPIKeyProfileTemplateService),
	fx.Provide(NewCompactAccountingService),
	fx.Invoke(func(writer *ForwardingObservationWriter, compact *CompactAccountingService) {
		writer.SetCompactAccountingService(compact)
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *SystemService) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.Start(ctx)
			},
			OnStop: func(ctx context.Context) error {
				svc.Stop()
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, models *ModelService, projects *ProjectService, auth *AuthService) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				if err := models.Start(ctx); err != nil {
					return err
				}
				if err := projects.Start(ctx); err != nil {
					models.Stop()
					return err
				}
				if err := auth.Start(ctx); err != nil {
					projects.Stop()
					models.Stop()
					return err
				}
				return nil
			},
			OnStop: func(ctx context.Context) error {
				auth.Stop()
				models.Stop()
				projects.Stop()
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *APIKeyService) {
		lc.Append(fx.Hook{
			OnStop: func(ctx context.Context) error {
				svc.Stop()
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, registry *LiveStreamRegistry) {
		var cancel context.CancelFunc
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				var bgCtx context.Context
				bgCtx, cancel = context.WithCancel(context.Background())
				registry.StartSweeper(bgCtx)
				return nil
			},
			OnStop: func(ctx context.Context) error {
				if cancel != nil {
					cancel()
				}
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *ChannelService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				if err := svc.StartExecutionSnapshot(ctx); err != nil {
					return err
				}
				go func() {
					defer func() {
						if r := recover(); r != nil {
							log.Error(context.Background(), "initChannelPerformances panicked", log.Any("panic", r))
						}
					}()
					svc.initChannelPerformances(context.Background())
				}()
				return svc.RegisterScheduledTasks(ctx, s)
			},
			OnStop: func(ctx context.Context) error {
				svc.Stop()
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *DataStorageService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.RegisterScheduledTasks(ctx, s)
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *ChannelProbeService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.RegisterScheduledTasks(ctx, s)
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *PromptService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.RegisterScheduledTasks(ctx, s)
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *PromptProtectionRuleService) {
		lc.Append(fx.Hook{
			OnStop: func(ctx context.Context) error {
				svc.Stop()
				return nil
			},
		})
	}),
	fx.Invoke(func(lc fx.Lifecycle, svc *ProviderQuotaService, s *scheduler.Scheduler) {
		lc.Append(fx.Hook{
			OnStart: func(ctx context.Context) error {
				return svc.RegisterScheduledTasks(ctx, s)
			},
		})
	}),
)
