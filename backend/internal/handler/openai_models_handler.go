package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *GatewayHandler) pinnedOpenAIModels(c *gin.Context, key *service.APIKey) {
	if c.Request.Context().Err() != nil {
		return
	}
	if h.openAIGatewayService == nil {
		writeOpenAIModelsError(c, http.StatusInternalServerError, "api_error", "OpenAI model discovery is not configured")
		return
	}
	etag := c.GetHeader("If-None-Match")
	if c.Param("model") != "" {
		etag = "" // A collection ETag cannot validate a single-model representation.
	}
	response, account, err := h.openAIGatewayService.FetchPinnedOpenAIModelsListForKey(
		c.Request.Context(), key, h.maxAccountSwitches, etag,
	)
	if c.Request.Context().Err() != nil {
		return
	}
	if err != nil {
		if errors.Is(err, service.ErrNoPinnedCodexModelsAccounts) {
			writeOpenAIModelsError(c, http.StatusServiceUnavailable, "upstream_error", "No available OpenAI model discovery accounts")
			return
		}
		writeOpenAIModelsError(c, infraerrors.Code(err), "upstream_error", infraerrors.Message(err))
		return
	}
	setOpsSelectedAccount(c, account.ID, account.Platform)
	writeOpenAIModelsResponse(c, response)
}

func writeOpenAIModelsError(c *gin.Context, status int, errorType, message string) {
	c.JSON(status, gin.H{"error": gin.H{"type": errorType, "message": message}})
}

func writeOpenAIModelsResponse(c *gin.Context, manifest *service.OpenAIModelsResponse) {
	if c.Param("model") != "" {
		writeRetrievedModel(c, manifest.Body)
		return
	}
	if manifest.ETag != "" {
		c.Header("ETag", manifest.ETag)
	}
	if manifest.NotModified {
		c.Status(http.StatusNotModified)
		c.Writer.WriteHeaderNow()
		return
	}
	c.Data(http.StatusOK, "application/json", manifest.Body)
}

// Both discovery endpoints consume the same final catalogue, after group/platform
// selection and allowlist filtering. Preserve every field on the selected entry.
func writeModelsListResponse(c *gin.Context, models any) {
	writeModelCatalogResponse(c, models, nil)
}

func writeModelCatalogResponse(c *gin.Context, models any, persistent map[string]bool) {
	var group *service.Group
	if key, ok := middleware2.GetAPIKeyFromContext(c); ok && key != nil {
		group = key.Group
	}
	response := gin.H{"object": "list", "data": modelListWithCapabilities(models, group, persistent, service.CatalogOutputTokens)}
	if c.Param("model") == "" {
		c.JSON(http.StatusOK, response)
		return
	}
	body, err := json.Marshal(response)
	if err != nil {
		writeOpenAIModelsError(c, http.StatusInternalServerError, "api_error", "Failed to encode model catalogue")
		return
	}
	writeRetrievedModel(c, body)
}

// Enrich only the IDs already selected by the group and channel filters.
// Preserve the native fields and leave the shared default slices untouched.
func modelListWithCapabilities(models any, group *service.Group, persistent map[string]bool, outputLimit func(string) int) any {
	switch items := models.(type) {
	case []openai.Model:
		type item struct {
			openai.Model
			SupportsPersistent bool     `json:"supports_persistent,omitempty"`
			MaxOutputTokens    int      `json:"max_output_tokens,omitempty"`
			ThinkingLevels     []string `json:"thinking_levels,omitzero"`
		}
		out := make([]item, len(items))
		for i, model := range items {
			out[i] = item{model, persistent[model.ID], outputLimit(model.ID), service.CatalogThinkingLevels(model.ID, group)}
		}
		return out
	case []claude.Model:
		type item struct {
			claude.Model
			MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
			ThinkingLevels  []string `json:"thinking_levels,omitzero"`
		}
		out := make([]item, len(items))
		for i, model := range items {
			out[i] = item{model, outputLimit(model.ID), service.CatalogThinkingLevels(model.ID, group)}
		}
		return out
	case []geminicli.Model:
		type item struct {
			geminicli.Model
			MaxOutputTokens int `json:"max_output_tokens,omitempty"`
		}
		out := make([]item, len(items))
		for i, model := range items {
			out[i] = item{model, outputLimit(model.ID)}
		}
		return out
	}
	return models
}

func writeRetrievedModel(c *gin.Context, body []byte) {
	var catalog struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil {
		writeOpenAIModelsError(c, http.StatusBadGateway, "upstream_error", "Invalid model catalogue")
		return
	}
	modelID := c.Param("model")
	for _, raw := range catalog.Data {
		var model map[string]json.RawMessage
		if err := json.Unmarshal(raw, &model); err != nil {
			writeOpenAIModelsError(c, http.StatusBadGateway, "upstream_error", "Invalid model catalogue entry")
			return
		}
		var id string
		if err := json.Unmarshal(model["id"], &id); err != nil {
			writeOpenAIModelsError(c, http.StatusBadGateway, "upstream_error", "Invalid model catalogue ID")
			return
		}
		if id == modelID {
			c.Data(http.StatusOK, "application/json", raw)
			return
		}
	}
	c.JSON(http.StatusNotFound, gin.H{"error": gin.H{
		"type": "invalid_request_error", "code": "model_not_found", "param": "model",
		"message": fmt.Sprintf("Model %q does not exist or is not available for this group", modelID),
	}})
}
