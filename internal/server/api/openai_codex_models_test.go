package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestOpenAIHandlers_ListModels_CodexCatalog(t *testing.T) {
	client, channelSvc, systemSvc, _, ctx := setupOpenAIRetrieveTest(t)
	require.NoError(t, systemSvc.SetModelSettings(ctx, biz.SystemModelSettings{
		QueryAllChannelModels: true, DefaultModelAPIIncludeAll: true,
	}))
	available := []string{
		"gpt-6.2-sol", "gpt-6-luna", "codex-auto-review", "gpt-5.6-luna", "gpt-5.6-terra", "gpt-reserve",
		"gpt-6.2-astra", "gpt-6.1-sol", "gemini-4-neon", "claude-opus-5-5", "gpt-image-2",
	}
	ch, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Codex models fixture").
		SetBaseURL("https://example.invalid/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "fixture-key"}).
		SetSupportedModels(available).
		SetDefaultTestModel("gpt-6-luna").
		SetStatus(channel.StatusEnabled).
		Save(ctx)
	require.NoError(t, err)
	channelSvc.SetEnabledChannelsForTest([]*biz.Channel{{Channel: ch}})

	// The project denies astra, and the key denies 6.1-sol. Both are in the
	// catalog adapter's compatibility table and would leak without scoping.
	projectModels := append([]string{}, available[:6]...)
	projectModels = append(projectModels, available[7:]...)
	key := &ent.APIKey{
		Profiles: &objects.APIKeyProfiles{ActiveProfile: "key", Profiles: []objects.APIKeyProfile{{
			Name:     "key",
			ModelIDs: append(append([]string{}, available[:7]...), available[8:]...),
		}}},
		Edges: ent.APIKeyEdges{Project: &ent.Project{Profiles: &objects.ProjectProfiles{
			ActiveProfile: "project", Profiles: []objects.ProjectProfile{{Name: "project", ModelIDs: &projectModels}},
		}}},
	}
	handlers := &OpenAIHandlers{
		ModelService:  biz.NewModelService(biz.ModelServiceParams{ChannelService: channelSvc, SystemService: systemSvc, Ent: client}),
		SystemService: systemSvc,
		EntClient:     client,
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(contexts.WithAPIKey(authz.WithTestBypass(ent.NewContext(c.Request.Context(), client)), key))
	})
	router.GET("/v1/models", handlers.ListModels)
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/models"+query, nil))
		require.Equal(t, http.StatusOK, w.Code)
		return w
	}

	openAIList := func(query string) []OpenAIModel {
		var catalog struct {
			Object string        `json:"object"`
			Data   []OpenAIModel `json:"data"`
		}
		require.NoError(t, json.Unmarshal(get(query).Body.Bytes(), &catalog))
		require.Equal(t, "list", catalog.Object)
		return catalog.Data
	}
	standard := openAIList("?include=all")
	require.Len(t, standard, 9)
	// Lists originating from channel maps are unordered in the standard API.
	require.ElementsMatch(t, standard, openAIList("?include=all&client_version="))
	require.ElementsMatch(t, standard, openAIList("?include=all&client_version=%20"))

	// A Codex request does not hydrate OpenAI's include=all metadata.
	handlers.EntClient = nil
	w := get("?client_version=0.169.0&include=all")
	require.Less(t, w.Body.Len(), 32*1024)
	var envelope map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	require.Len(t, envelope, 1)
	var models []struct {
		Slug       string           `json:"slug"`
		Visibility string           `json:"visibility"`
		Supported  bool             `json:"supported_in_api"`
		Effort     string           `json:"default_reasoning_level"`
		Reasoning  []codexReasoning `json:"supported_reasoning_levels"`
		Window     int              `json:"context_window"`
		MaxWindow  int              `json:"max_context_window"`
		Prompt     string           `json:"base_instructions"`
		Modalities []string         `json:"input_modalities"`
	}
	require.NoError(t, json.Unmarshal(envelope["models"], &models))
	require.Len(t, models, 6)
	for i, m := range models {
		require.Equal(t, available[i], m.Slug)
		require.True(t, m.Supported)
		require.NotEmpty(t, m.Prompt)
		require.NotEmpty(t, m.Reasoning)
		require.Equal(t, "low", m.Reasoning[0].Effort)
		if i < 2 {
			require.Equal(t, "list", m.Visibility)
			require.Equal(t, []string{"high", "medium"}[i], m.Effort)
			require.Equal(t, []int{600_000, 500_000}[i], m.Window)
			require.Equal(t, m.Window, m.MaxWindow)
			require.Equal(t, []string{"text", "image"}, m.Modalities)
			require.Equal(t, "xhigh", m.Reasoning[len(m.Reasoning)-1].Effort)
		} else {
			require.Equal(t, "hide", m.Visibility)
		}
	}

	projectModels = []string{}
	require.JSONEq(t, `{"models":[]}`, get("?client_version=0.169.0").Body.String())
}
