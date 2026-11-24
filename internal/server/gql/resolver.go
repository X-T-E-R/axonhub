package gql

import (
	"errors"

	"github.com/99designs/gqlgen/graphql"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/server/backup"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/gc"
	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/internal/server/scheduler"
	"github.com/looplj/axonhub/internal/server/video_storage"
	"github.com/looplj/axonhub/llm/httpclient"
)

// This file will not be regenerated automatically.
//
// It serves as dependency injection for your app, add any dependencies you require here.

// ErrNotOwner is returned when a non-owner user attempts an owner-only operation.
var ErrNotOwner = errors.New("permission denied: owner access required")

// Resolver is the resolver root.
type Resolver struct {
	client                         *ent.Client
	authService                    *biz.AuthService
	apiKeyService                  *biz.APIKeyService
	userService                    *biz.UserService
	systemService                  *biz.SystemService
	channelService                 *biz.ChannelService
	outboundProxyService           *biz.OutboundProxyService
	requestService                 *biz.RequestService
	quotaService                   *biz.QuotaService
	projectService                 *biz.ProjectService
	dataStorageService             *biz.DataStorageService
	roleService                    *biz.RoleService
	traceService                   *biz.TraceService
	threadService                  *biz.ThreadService
	channelOverrideTemplateService *biz.ChannelOverrideTemplateService
	apiKeyProfileTemplateService   *biz.APIKeyProfileTemplateService
	modelService                   *biz.ModelService
	backupService                  *backup.BackupService
	channelProbeService            *biz.ChannelProbeService
	promptService                  *biz.PromptService
	promptProtectionRuleService    *biz.PromptProtectionRuleService
	providerQuotaService           *biz.ProviderQuotaService
	kikiTelemetryService           *biz.KikiTelemetryService
	scheduler                      *scheduler.Scheduler
	modelFetcher                   *biz.ModelFetcher
	defaultSelector                *orchestrator.DefaultSelector
	candidateSelectorDiagnostics   *orchestrator.CandidateSelectorDiagnostics
	channelLimiterManager          *orchestrator.ChannelLimiterManager
	TestChannelOrchestrator        *orchestrator.TestChannelOrchestrator
	gcWorker                       *gc.Worker
	videoWorker                    *video_storage.Worker
}

// NewSchema creates a graphql executable schema.
func NewSchema(
	client *ent.Client,
	authService *biz.AuthService,
	apiKeyService *biz.APIKeyService,
	userService *biz.UserService,
	systemService *biz.SystemService,
	channelService *biz.ChannelService,
	outboundProxyService *biz.OutboundProxyService,
	requestService *biz.RequestService,
	quotaService *biz.QuotaService,
	projectService *biz.ProjectService,
	dataStorageService *biz.DataStorageService,
	roleService *biz.RoleService,
	traceService *biz.TraceService,
	threadService *biz.ThreadService,
	usageLogService *biz.UsageLogService,
	channelOverrideTemplateService *biz.ChannelOverrideTemplateService,
	apiKeyProfileTemplateService *biz.APIKeyProfileTemplateService,
	modelService *biz.ModelService,
	backupService *backup.BackupService,
	channelProbeService *biz.ChannelProbeService,
	promptService *biz.PromptService,
	promptProtectionRuleService *biz.PromptProtectionRuleService,
	providerQuotaService *biz.ProviderQuotaService,
	kikiTelemetryService *biz.KikiTelemetryService,
	scheduler *scheduler.Scheduler,
	defaultSelector *orchestrator.DefaultSelector,
	candidateSelectorDiagnostics *orchestrator.CandidateSelectorDiagnostics,
	channelLimiterManager *orchestrator.ChannelLimiterManager,
	httpClient *httpclient.HttpClient,
	gcWorker *gc.Worker,
	videoWorker *video_storage.Worker,
) graphql.ExecutableSchema {
	modelFetcher := biz.NewModelFetcher(httpClient, channelService)

	return NewExecutableSchema(Config{
		Resolvers: &Resolver{
			client:                         client,
			authService:                    authService,
			apiKeyService:                  apiKeyService,
			userService:                    userService,
			systemService:                  systemService,
			channelService:                 channelService,
			outboundProxyService:           outboundProxyService,
			requestService:                 requestService,
			quotaService:                   quotaService,
			projectService:                 projectService,
			dataStorageService:             dataStorageService,
			roleService:                    roleService,
			traceService:                   traceService,
			threadService:                  threadService,
			channelOverrideTemplateService: channelOverrideTemplateService,
			apiKeyProfileTemplateService:   apiKeyProfileTemplateService,
			modelService:                   modelService,
			backupService:                  backupService,
			channelProbeService:            channelProbeService,
			promptService:                  promptService,
			promptProtectionRuleService:    promptProtectionRuleService,
			providerQuotaService:           providerQuotaService,
			kikiTelemetryService:           kikiTelemetryService,
			scheduler:                      scheduler,
			modelFetcher:                   modelFetcher,
			defaultSelector:                defaultSelector,
			candidateSelectorDiagnostics:   candidateSelectorDiagnostics,
			channelLimiterManager:          channelLimiterManager,
			TestChannelOrchestrator:        orchestrator.NewTestChannelOrchestrator(channelService, requestService, systemService, usageLogService, promptProtectionRuleService, httpClient),
			gcWorker:                       gcWorker,
			videoWorker:                    videoWorker,
		},
	})
}
