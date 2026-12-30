package service

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
)

// Native Messages requires max_tokens. Match the iAgent Claude fallback
// only for recognized, resolved Claude models without a caller limit.
const claudeCompatOutputTokens = 32_768

// Resolve only the mapped target. Do not infer the target from a public
// alias or from a similarly named model in another provider's catalog.
func isClaudeOutputTarget(model string) bool {
	return claude.ThinkingModelID(model) != "" ||
		(strings.HasPrefix(strings.ToLower(model), "claude-") && CatalogOutputTokens(model) > 0)
}

// The stored snapshot is a struct immediately after sync and a JSON object
// after a database/cache reload. Read just one entry on the hot path.
func channelOutputLimit(account *Account, model string) int {
	if account == nil {
		return 0
	}
	switch snapshot := account.Extra[UpstreamModelMetadataExtraKey].(type) {
	case UpstreamModelMetadataSnapshot:
		return int(snapshot.Models[model].MaxOutputTokens)
	case map[string]any:
		models, _ := snapshot["models"].(map[string]any)
		m, _ := models[model].(map[string]any)
		n, _ := asInt(m["max_output_tokens"])
		return n
	}
	return 0
}

func defaultBridgeLimit(account *Account, model string, fallback int) int {
	limit := CatalogOutputTokens(model)
	if limit <= 0 {
		limit = fallback
	}
	if upstream := channelOutputLimit(account, model); upstream > 0 && upstream < limit {
		return upstream
	}
	return limit
}

// Chat's converter otherwise treats a non-positive limit as omitted. Do
// not broaden an invalid caller budget into a provider default. As in the
// Chat converter, max_completion_tokens wins if both fields are present.
func chatForGoogleBridge(req *apicompat.ChatCompletionsRequest) (*apicompat.ResponsesRequest, error) {
	if req.MaxCompletionTokens != nil {
		if *req.MaxCompletionTokens <= 0 {
			return nil, fmt.Errorf("max_completion_tokens must be a positive integer")
		}
	} else if req.MaxTokens != nil && *req.MaxTokens <= 0 {
		return nil, fmt.Errorf("max_tokens must be a positive integer")
	}
	// The OpenAI Responses minimum does not apply on this route.
	return apicompat.ChatCompletionsToResponsesForGeminiWithMinOutputTokens(req, 1)
}

// Legacy normalization is designed for OpenAI. Read the post-policy input
// again so it cannot replace a native cap with an alias or apply an OpenAI
// minimum when Responses is just an intermediate format.
func restoreResponsesLimit(req *apicompat.ResponsesRequest, ingress []byte) error {
	for _, key := range []string{"max_output_tokens", "max_completion_tokens", "max_tokens"} {
		raw := gjson.GetBytes(ingress, key)
		if raw.Type == gjson.Null {
			continue
		}
		n, err := strconv.Atoi(raw.Raw)
		if raw.Type != gjson.Number || err != nil || n <= 0 {
			return fmt.Errorf("%s must be a positive integer", key)
		}
		req.MaxOutputTokens = &n
		break
	}
	return nil
}

// An intermediate Messages request carries history and tool calls. Its
// required default (8192) and Anthropic thinking padding do not belong on a
// different protocol. Keep zero until the final model and its route are known.
func messagesForGoogleBridge(req *apicompat.ResponsesRequest) (*apicompat.AnthropicRequest, error) {
	message, err := apicompat.ResponsesToAnthropicRequest(req)
	if err != nil {
		return nil, err
	}
	message.MaxTokens = 0
	if req.MaxOutputTokens != nil && *req.MaxOutputTokens > 0 {
		message.MaxTokens = *req.MaxOutputTokens
	}
	return message, nil
}
