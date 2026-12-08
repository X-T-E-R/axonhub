package orchestrator

import (
	"context"
	"net/http"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/metrics"
	"github.com/looplj/axonhub/internal/pkg/xcontext"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/pipeline/cc"
	"github.com/looplj/axonhub/llm/pipeline/stream"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func NewChatCompletionOrchestrator(
	channelService *biz.ChannelService,
	defaultSelector *DefaultSelector,
	requestService *biz.RequestService,
	httpClient *httpclient.HttpClient,
	inbound transformer.Inbound,
	systemService *biz.SystemService,
	usageLogService *biz.UsageLogService,
	promptService *biz.PromptService,
	quotaService *biz.QuotaService,
	promptProtectionRuleService *biz.PromptProtectionRuleService,
	liveStreamRegistry *biz.LiveStreamRegistry,
	channelLimiterManager *ChannelLimiterManager,
	quotaProvider ProviderQuotaStatusProvider,
) *ChatCompletionOrchestrator {
	rateLimitTracker := NewChannelRequestTracker()

	channelService.SetChannelLimiterForgetter(channelLimiterManager)

	channelLimiterMetrics, err := NewChannelLimiterMetrics(metrics.Meter, channelLimiterManager)
	if err != nil {
		log.Warn(context.Background(), "failed to register channel limiter metrics, continuing without them", log.Cause(err))
		channelLimiterMetrics = nil
	}

	// Initialize model circuit breaker
	modelCircuitBreaker := biz.NewModelCircuitBreaker()

	rateLimitStrategy := NewRateLimitAwareStrategy(rateLimitTracker, channelLimiterManager)
	quotaStrategy := NewQuotaAwareStrategy(quotaProvider, systemService)

	adaptiveLoadBalancer := NewLoadBalancer(systemService, channelService,
		NewTraceAwareStrategy(requestService),
		NewErrorAwareStrategy(channelService),
		NewWeightRoundRobinStrategy(channelService),
		NewLatencyAwareStrategy(channelService),
		rateLimitStrategy,
		quotaStrategy,
	)

	failoverLoadBalancer := NewLoadBalancer(systemService, channelService,
		NewWeightStrategy(), NewRandomStrategy(), rateLimitStrategy, quotaStrategy)

	circuitBreakerLoadBalancer := NewLoadBalancer(systemService, channelService,
		NewWeightStrategy(), NewModelAwareCircuitBreakerStrategy(modelCircuitBreaker), rateLimitStrategy, quotaStrategy)

	roundRobinHealthFilter := NewRoundRobinHealthStrategy(channelService)
	roundRobinLoadBalancer := NewLoadBalancer(systemService, channelService,
		NewRoundRobinStrategy(channelService),
		rateLimitStrategy,
		quotaStrategy,
	).WithoutWeightTieBreaker().WithRoundRobinHealthFilter(roundRobinHealthFilter)

	return &ChatCompletionOrchestrator{
		Inbound:            inbound,
		RequestService:     requestService,
		ChannelService:     channelService,
		SystemService:      systemService,
		UsageLogService:    usageLogService,
		QuotaService:       quotaService,
		LiveStreamRegistry: liveStreamRegistry,
		PromptProvider:     promptService,
		PromptProtecter:    promptProtectionRuleService,
		Middlewares: []pipeline.Middleware{
			cc.StripBillingHeaderCCH(),
			stream.EnsureUsage(),
		},
		PipelineFactory:            pipeline.NewFactory(httpClient),
		ModelMapper:                NewModelMapper(),
		channelSelector:            defaultSelector,
		channelLimiterManager:      channelLimiterManager,
		channelLimiterMetrics:      channelLimiterMetrics,
		rateLimitTracker:           rateLimitTracker,
		adaptiveLoadBalancer:       adaptiveLoadBalancer,
		failoverLoadBalancer:       failoverLoadBalancer,
		circuitBreakerLoadBalancer: circuitBreakerLoadBalancer,
		roundRobinLoadBalancer:     roundRobinLoadBalancer,
		modelCircuitBreaker:        modelCircuitBreaker,
		quotaProvider:              quotaProvider,
		proxy:                      nil,
	}
}

type ChatCompletionOrchestrator struct {
	Inbound            transformer.Inbound
	RequestService     *biz.RequestService
	ChannelService     *biz.ChannelService
	SystemService      *biz.SystemService
	UsageLogService    *biz.UsageLogService
	QuotaService       *biz.QuotaService
	LiveStreamRegistry *biz.LiveStreamRegistry
	PromptProvider     PromptProvider
	PromptProtecter    PromptProtecter
	Middlewares        []pipeline.Middleware
	PipelineFactory    *pipeline.Factory
	ModelMapper        *ModelMapper

	// The runtime fields.

	// The default channel selector.
	channelSelector CandidateSelector
	// The load balancer for channel load balancing.
	adaptiveLoadBalancer       *LoadBalancer
	failoverLoadBalancer       *LoadBalancer
	circuitBreakerLoadBalancer *LoadBalancer
	roundRobinLoadBalancer     *LoadBalancer
	// channelLimiterManager owns per-channel concurrency admission control and
	// supplies in-flight / queue stats to the rate-limit-aware load-balancer strategy.
	channelLimiterManager *ChannelLimiterManager
	// channelLimiterMetrics emits OTel metrics for the limiter (gauges + counters
	// + histogram). May be nil in test setups that skip metric registration.
	channelLimiterMetrics *ChannelLimiterMetrics
	// The rate limit tracker for rate limit aware load balancing.
	rateLimitTracker *ChannelRequestTracker
	// The model circuit breaker for circuit-breaker load balancing.
	modelCircuitBreaker *biz.ModelCircuitBreaker
	// The provider quota status provider for quota-aware load balancing and selection.
	quotaProvider ProviderQuotaStatusProvider

	// proxy is the proxy configuration for testing
	// If set, it will override the channel's default proxy configuration
	proxy *httpclient.ProxyConfig
}

func (processor *ChatCompletionOrchestrator) WithChannelSelector(selector CandidateSelector) *ChatCompletionOrchestrator {
	c := *processor
	c.channelSelector = selector

	return &c
}

func (processor *ChatCompletionOrchestrator) WithAllowedChannels(allowedChannelIDs []int) *ChatCompletionOrchestrator {
	c := *processor
	c.channelSelector = WithSelectedChannelsSelector(processor.channelSelector, allowedChannelIDs)

	return &c
}

func (processor *ChatCompletionOrchestrator) WithProxy(proxy *httpclient.ProxyConfig) *ChatCompletionOrchestrator {
	c := *processor
	c.proxy = proxy

	return &c
}

type ChatCompletionResult struct {
	ChatCompletion                *httpclient.Response
	ChatCompletionStream          streams.Stream[*httpclient.StreamEvent]
	ProviderResponseHeaders       http.Header
	FullResponseHeaderPassThrough bool
}

func (processor *ChatCompletionOrchestrator) Process(ctx context.Context, request *httpclient.Request) (ChatCompletionResult, error) {
	return processor.process(ctx, request, nil)
}

// ProcessWithStreamLivenessObserver processes a request while reporting
// transport-only stream milestones needed by the downstream SSE lifecycle.
func (processor *ChatCompletionOrchestrator) ProcessWithStreamLivenessObserver(
	ctx context.Context,
	request *httpclient.Request,
	observer StreamLivenessObserver,
) (ChatCompletionResult, error) {
	return processor.process(ctx, request, observer)
}

func (processor *ChatCompletionOrchestrator) process(
	ctx context.Context,
	request *httpclient.Request,
	streamLivenessObserver StreamLivenessObserver,
) (ChatCompletionResult, error) {
	// The context is system bypassed to allow the orchestrator to access the system settings.
	ctx = authz.WithSystemBypass(ctx, "process-chat-completion")
	ctx = contexts.EnsureContainer(ctx)
	ctx = processor.RequestService.ForwardingObservationContext(ctx)
	streamOwnsObservation := false
	defer func() {
		if !streamOwnsObservation {
			biz.EndForwardingObservation(ctx)
		}
	}()

	apiKey, _ := contexts.GetAPIKey(ctx)

	// Get retry policy from system settings
	retryPolicy := processor.SystemService.RetryPolicyOrDefault(ctx)
	securitySettings := processor.SystemService.SecuritySettingsOrDefault(ctx)

	strategy := deriveLoadBalancerStrategy(retryPolicy, apiKey)
	if log.DebugEnabled(ctx) && !shared.SensitivePayloadLoggingDisabled(ctx) {
		log.Debug(ctx, "chat request received",
			log.String("request_body", string(request.Body)),
			log.Any("request_headers", request.Headers),
			log.Any("retry_policy", retryPolicy),
			log.String("system_load_balance_strategy", retryPolicy.LoadBalancerStrategy),
			log.String("load_balance_strategy", strategy),
		)
	}

	loadBalancer := processor.adaptiveLoadBalancer

	switch strategy {
	case biz.LoadBalancerStrategyAdaptive:
		loadBalancer = processor.adaptiveLoadBalancer
	case biz.LoadBalancerStrategyFailover:
		loadBalancer = processor.failoverLoadBalancer
	case biz.LoadBalancerStrategyCircuitBreaker:
		loadBalancer = processor.circuitBreakerLoadBalancer
	case biz.LoadBalancerStrategyRoundRobin:
		loadBalancer = processor.roundRobinLoadBalancer
	default:
		// Default to adaptive load balancer
	}

	state := &PersistenceState{
		APIKey:                apiKey,
		RequestService:        processor.RequestService,
		SystemService:         processor.SystemService,
		UsageLogService:       processor.UsageLogService,
		ChannelService:        processor.ChannelService,
		PromptProvider:        processor.PromptProvider,
		PromptProtecter:       processor.PromptProtecter,
		RetryPolicyProvider:   processor.SystemService,
		CandidateSelector:     processor.channelSelector,
		LoadBalancer:          loadBalancer,
		ModelMapper:           processor.ModelMapper,
		Proxy:                 processor.proxy,
		CurrentCandidateIndex: 0,
	}

	var cyberSessionState *cyberSessionRequestState
	if securitySettings.CyberSessionBlockEnabled {
		cyberSessionState = newCyberSessionRequestState(
			processor.SystemService,
			securitySettings.CyberSessionBlockTTLSeconds,
		)
		state.cyberSession = cyberSessionState
	}

	var pipelineOpts []pipeline.Option

	// Only apply retry if policy is enabled
	if retryPolicy.Enabled {
		pipelineOpts = append(pipelineOpts, pipeline.WithRetry(
			retryPolicy.MaxChannelRetries,
			retryPolicy.MaxSingleChannelRetries,
			time.Duration(retryPolicy.RetryDelayMs)*time.Millisecond,
		))

		if retryPolicy.EmptyResponseDetection {
			pipelineOpts = append(pipelineOpts, pipeline.WithEmptyResponseDetection(retryPolicy.EmptyResponseTextPatterns...))
		}

		pipelineOpts = append(pipelineOpts, pipeline.WithResponseTimeouts(
			time.Duration(retryPolicy.StreamFirstEventTimeoutSeconds)*time.Second,
			time.Duration(retryPolicy.NonStreamResponseTimeoutSeconds)*time.Second,
		))
	}
	commitObserver, hasCommitObserver := streamLivenessObserver.(downstreamCommitObserver)
	pipelineOpts = append(pipelineOpts, pipeline.WithRetryAllowed(func() bool {
		// Native WS has no exactly-once/retrieve contract.
		if shared.NativeResponsesWebSocket(ctx) || (hasCommitObserver && commitObserver.IsDownstreamCommitted()) {
			return false
		}
		return cyberSessionState == nil || !cyberSessionState.retryBlocked(ctx)
	}))

	var middlewares []pipeline.Middleware

	// Add global middlewares
	middlewares = append(middlewares, processor.Middlewares...)

	inbound, outbound := NewPersistentTransformers(state, processor.Inbound)
	codexAgentToolAliases := newCodexAgentToolAliasState(outbound)

	// Add inbound middlewares (executed after inbound.TransformRequest)
	middlewares = append(middlewares,
		enforceQuota(inbound, processor.QuotaService),
		applyAutoReasoningEffort(processor.SystemService),
		checkApiKeyModelAccess(inbound),
		applyModelMapping(inbound),
		enforceModelQuota(inbound, processor.QuotaService),
		injectPrompts(inbound),
		protectPrompts(inbound),
		applyChannelKeyCacheAffinity(),
		captureSessionAffinityIngress(inbound),
		selectCandidates(inbound, processor.quotaProvider, processor.SystemService),
		// Response pass-through middlewares run before persistRequest so the raw provider
		// response is saved when pass-through is enabled.
		applyPassThroughResponse(outbound, processor.SystemService),
		applyPassThroughStream(outbound, processor.SystemService),
		reconcileBoundedResponseModel(outbound),
		reconcileBoundedResponseStreamModel(outbound),
		// Restore Codex aliases only after the pipeline has selected transformed or
		// pass-through output, leaving provider execution evidence untouched.
		codexAgentToolAliases.responseMiddleware(),
		codexAgentToolAliases.streamMiddleware(),
		persistRequest(inbound),
	)
	if cyberSessionState != nil {
		middlewares = append(middlewares, &cyberSessionAdmissionMiddleware{
			state:    state,
			blocking: cyberSessionState,
		})
	}

	// Add outbound middlewares (executed after outbound.TransformRequest)
	middlewares = append(middlewares,
		requireNativeResponsesWebSocketFormat(outbound),
		captureBoundedReasoningWire(outbound),
		// AxonHub full pass-through preserves the original AxonHub API path/query/body
		// before normal body/header override operations run.
		applyAxonHubFullPassThroughRequest(outbound),
		// applyPassThroughBody runs before override operations so overrides can still modify the pass-through body.
		applyPassThroughRequestBody(outbound, processor.SystemService),
		applyOverrideRequestBody(outbound),
		// Codex agent aliases must see the final request body and be persisted as sent.
		codexAgentToolAliases.requestMiddleware(),
		// Model reasoning bounds take precedence over raw pass-through and body
		// overrides. Restore the provider transformer's already-mapped wire fields.
		reconcileBoundedReasoningWire(outbound),
		// applyUserAgentPassThrough runs before header overrides to set the initial
		// User-Agent value (either from client pass-through or default "axonhub/1.0").
		// This allows override headers to modify the User-Agent if configured.
		applyUserAgentPassThrough(outbound, processor.SystemService),
		applyOverrideRequestHeaders(outbound),
		applySessionAffinityAndIDRewrite(outbound),
		pipeline.OnRawRequest("client-request-correlation", func(ctx context.Context, req *httpclient.Request) (*httpclient.Request, error) {
			req.Headers = httpclient.ApplyClientRequestID(ctx, req.Headers)
			return req, nil
		}),
		applyNativeWSTurnMetadata(),
	)
	if streamLivenessObserver != nil {
		// Publish the selected channel policy after request pass-through has been
		// resolved, but before admission control or provider I/O can block. This lets
		// full pass-through streams retain their upstream response headers before a
		// downstream heartbeat commits the response.
		middlewares = append(middlewares, newStreamLivenessSelectionMiddleware(state, streamLivenessObserver))
	}
	middlewares = append(middlewares,

		// Unified performance tracking middleware.
		withPerformanceRecording(outbound),

		withModelCircuitBreaker(outbound, processor.modelCircuitBreaker, strategy),

		// The request execution middleware must be the final middleware
		// to ensure that the request execution is created with the correct request bodys.
		persistRequestExecution(outbound),

		// Forward the events to the live streaming.
		withLivePreview(state, processor.SystemService, processor.LiveStreamRegistry),

		// Per-channel concurrency admission runs before RPM admission so a locally
		// rejected queue attempt does not consume RPM for a request that never
		// reached upstream.
		withChannelLimiter(outbound, processor.channelLimiterManager, processor.channelLimiterMetrics),
		// Strict single-instance RPM admission for every outbound attempt.
		withRateLimitAdmission(outbound, processor.rateLimitTracker),
		// Rate limit tracking middleware for TPM and provider cooldown signals.
		withRateLimitTracking(outbound, processor.rateLimitTracker),

		// Response pass-through capture middlewares must be last in the outbound list
		// so they run first in reverse order (before any other OnOutboundRawResponse/OnOutboundRawStream handlers).
		captureRawProviderResponse(outbound, processor.SystemService),
		captureRawProviderStream(outbound, processor.SystemService),
	)
	// Registered last so the reverse-order outbound stream chain reports
	// provider response headers before any middleware can pre-read the stream.
	if streamLivenessObserver != nil {
		middlewares = append(middlewares, newStreamLivenessMiddleware(state, streamLivenessObserver))
	}
	// Registered last so reverse-order raw response/error/stream callbacks see
	// the untouched upstream payload before pass-through or client rewriting.
	if cyberSessionState != nil {
		middlewares = append(middlewares, &cyberSessionObservationMiddleware{blocking: cyberSessionState})
	}
	// Registered absolutely last so reverse-order raw stream callbacks capture
	// the executor's response metadata before another middleware wraps the stream.
	middlewares = append(middlewares, captureProviderStreamResponse(outbound))

	pipelineOpts = append(pipelineOpts, pipeline.WithMiddlewares(middlewares...))

	pipe := processor.PipelineFactory.Pipeline(
		inbound,
		outbound,
		pipelineOpts...,
	)

	result, err := pipe.Process(ctx, request)
	if err != nil {
		requestContextErr := context.Cause(ctx)
		causalErr := terminalErrorCause(err, requestContextErr)
		persistCtx, cancel := xcontext.DetachWithTimeout(ctx, time.Second*10)
		defer cancel()

		// Update the last request execution status based on error if it exists
		// This ensures that when retry fails completely, the last execution is properly marked
		if requestExec := outbound.GetRequestExecution(); requestExec != nil {
			if updateErr := processor.RequestService.UpdateRequestExecutionStatusFromErrorWithMetrics(
				persistCtx,
				requestExec.ID,
				causalErr,
				requestContextErr,
				failureLatencyMetrics(state.Perf),
			); updateErr != nil {
				log.Warn(persistCtx, "Failed to update request execution status from error", log.Cause(updateErr))
			}
		}

		// Update the main request status based on error
		if request := outbound.GetRequest(); request != nil {
			if updateErr := processor.RequestService.UpdateRequestStatusFromErrorDetails(
				persistCtx,
				request.ID,
				causalErr,
				requestContextErr,
				state.currentAttemptErrorInfo(),
			); updateErr != nil {
				log.Warn(persistCtx, "Failed to update request status from error", log.Cause(updateErr))
			}
		}

		return ChatCompletionResult{}, err
	}

	// Return result based on stream type
	if result.Stream {
		var providerResponseHeaders http.Header
		if state.ProviderStreamResponse != nil {
			providerResponseHeaders = state.ProviderStreamResponse.Headers.Clone()
		}
		state.ReleaseRequestPayloads()
		streamOwnsObservation = true
		return ChatCompletionResult{
			ChatCompletion:                nil,
			ChatCompletionStream:          result.EventStream,
			ProviderResponseHeaders:       providerResponseHeaders,
			FullResponseHeaderPassThrough: state.PassThroughApplied,
		}, nil
	}

	return ChatCompletionResult{
		ChatCompletion:                result.Response,
		ChatCompletionStream:          nil,
		FullResponseHeaderPassThrough: state.PassThroughApplied,
	}, nil
}
