package api

import (
	"cmp"
	"slices"

	"github.com/looplj/axonhub/internal/server/biz"
)

// Codex parses this as ModelsResponse, not OpenAI's list/data envelope. The
// fields below follow openai/codex's protocol/src/openai_models.rs ModelInfo,
// including the legacy base_instructions required by older clients.
type codexModelsResponse struct {
	Models []codexCatalogModel `json:"models"`
}

type codexCatalogModel struct {
	Slug                  string           `json:"slug"`
	DisplayName           string           `json:"display_name"`
	Description           string           `json:"description"`
	DefaultReasoningLevel string           `json:"default_reasoning_level"`
	SupportedReasoning    []codexReasoning `json:"supported_reasoning_levels"`
	ShellType             string           `json:"shell_type"`
	Visibility            string           `json:"visibility"`
	SupportedInAPI        bool             `json:"supported_in_api"`
	Priority              int              `json:"priority"`
	BaseInstructions      string           `json:"base_instructions"`
	SupportVerbosity      bool             `json:"support_verbosity"`
	ApplyPatchToolType    string           `json:"apply_patch_tool_type,omitempty"`
	WebSearchToolType     string           `json:"web_search_tool_type"`
	TruncationPolicy      codexTruncation  `json:"truncation_policy"`
	SupportsParallelTools bool             `json:"supports_parallel_tool_calls"`
	ContextWindow         int              `json:"context_window,omitempty"`
	MaxContextWindow      int              `json:"max_context_window,omitempty"`
	EffectiveContext      int              `json:"effective_context_window_percent"`
	InputModalities       []string         `json:"input_modalities"`
	ExperimentalTools     []string         `json:"experimental_supported_tools"`
}

type codexReasoning struct {
	Effort      string `json:"effort"`
	Description string `json:"description"`
}

type codexTruncation struct {
	Mode  string `json:"mode"`
	Limit int    `json:"limit"`
}

type codexModelPresentation struct {
	priority      int
	contextWindow int
	effort        string
	hidden        bool
	multimodal    bool
	xhigh         bool
}

// Only publish known Responses aliases. A gpt- prefix by itself does not imply
// support (e.g. gpt-image). Authorization is still entirely decided upstream by
// ListEnabledModels; this table cannot add any model to the caller's catalog.
var codexModelPresentations = map[string]codexModelPresentation{
	// These three models ship with image input and xhigh in Codex's bundled catalog.
	"gpt-6.2-sol":       {priority: 1, contextWindow: 600_000, effort: "high", multimodal: true, xhigh: true},
	"gpt-6-luna":        {priority: 2, contextWindow: 500_000, effort: "medium", multimodal: true, xhigh: true},
	"gpt-6.2-astra":     {priority: 3, effort: "high", multimodal: true, xhigh: true},
	"gpt-6.1-sol":       {priority: 4, effort: "high"},
	"gpt-6-sol":         {priority: 5, effort: "high"},
	"gpt-5.6-sol":       {priority: 6, effort: "high"},
	"gpt-6.1-terra":     {priority: 7, effort: "medium"},
	"codex-auto-review": {priority: 8, effort: "low", hidden: true},
	"gpt-5.6-luna":      {priority: 9, effort: "low", hidden: true},
	"gpt-5.6-terra":     {priority: 10, effort: "low", hidden: true},
	"gpt-reserve":       {priority: 11, effort: "low", hidden: true},
}

// The base prompt and tool truncation follow the CPR Codex ModelsResponse
// adapter (gateway-api/src/openai/models.rs), without depending on CPR at runtime.
const codexBaseInstructions = "You are Codex, a coding agent. Follow the user's instructions and use the available tools to complete software engineering tasks. Inspect relevant files before editing, preserve unrelated changes, and verify the result."

var codexReasoningLevels = []codexReasoning{
	{Effort: "low", Description: "Fast responses with lighter reasoning"},
	{Effort: "medium", Description: "Balances speed and reasoning depth for everyday tasks"},
	{Effort: "high", Description: "Greater reasoning depth for complex problems"},
	{Effort: "xhigh", Description: "Extra high reasoning depth for complex problems"},
}

func codexModelCatalog(visibleModels []biz.ModelFacade) []codexCatalogModel {
	models := make([]codexCatalogModel, 0, min(len(visibleModels), len(codexModelPresentations)))
	for _, visible := range visibleModels {
		p, ok := codexModelPresentations[visible.ID]
		if !ok {
			continue
		}
		m := codexCatalogModel{
			Slug:                  visible.ID,
			DisplayName:           cmp.Or(visible.DisplayName, visible.ID),
			Description:           "Coding model on AxonHub",
			DefaultReasoningLevel: p.effort,
			SupportedReasoning:    codexReasoningLevels[:3],
			ShellType:             "shell_command",
			Visibility:            "list",
			SupportedInAPI:        true,
			Priority:              p.priority,
			BaseInstructions:      codexBaseInstructions,
			ApplyPatchToolType:    "freeform",
			WebSearchToolType:     "text",
			TruncationPolicy:      codexTruncation{Mode: "tokens", Limit: 10_000},
			SupportsParallelTools: true,
			ContextWindow:         p.contextWindow,
			MaxContextWindow:      p.contextWindow,
			EffectiveContext:      95,
			InputModalities:       []string{"text"},
			ExperimentalTools:     []string{},
		}
		if p.multimodal {
			m.InputModalities = []string{"text", "image"}
		}
		if p.xhigh {
			m.SupportedReasoning = codexReasoningLevels
		}
		if p.hidden {
			m.Visibility = "hide"
			m.Description = "Internal Codex helper model"
			m.SupportedReasoning = codexReasoningLevels[:1]
			m.ApplyPatchToolType = ""
			m.SupportsParallelTools = false
		}
		models = append(models, m)
	}
	slices.SortFunc(models, func(a, b codexCatalogModel) int {
		return cmp.Compare(a.Priority, b.Priority)
	})
	return models
}
