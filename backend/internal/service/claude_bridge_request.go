package service

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
)

// Restore the original Responses limit after legacy messages normalization.
// That step targets OpenAI, so it may have imposed its output floor or
// replaced a native cap with a Chat alias. Other Messages providers retain
// their own conversion rules.
func convertClaudeResponsesBridgeRequest(req *apicompat.ResponsesRequest, ingress []byte) (*apicompat.AnthropicRequest, error) {
	if claude.ThinkingModelID(req.Model) != "" {
		// Compatibility accounts may strip a catalog-only "none" before
		// selecting their protocol. For a mapped Claude target, restore an
		// explicit opt-out before conversion or let the bridge reject it.
		if req.Reasoning == nil || req.Reasoning.Effort == "" {
			effort := gjson.GetBytes(ingress, "reasoning.effort")
			if !effort.Exists() && gjson.GetBytes(ingress, "messages").IsArray() && !gjson.GetBytes(ingress, "input").Exists() {
				effort = gjson.GetBytes(ingress, "reasoning_effort")
			}
			if effort.Str == "none" {
				if req.Reasoning == nil {
					req.Reasoning = &apicompat.ResponsesReasoning{}
				}
				req.Reasoning.Effort = "none"
			}
		}
		for _, key := range []string{"max_output_tokens", "max_completion_tokens", "max_tokens"} {
			raw := gjson.GetBytes(ingress, key)
			if raw.Type == gjson.Null {
				continue
			}
			n, err := strconv.Atoi(raw.Raw)
			if raw.Type != gjson.Number || err != nil || n <= 0 {
				return nil, fmt.Errorf("%s must be a positive integer", key)
			}
			req.MaxOutputTokens = &n
			break
		}
	}
	return convertClaudeBridgeRequest(req, ingress)
}

// Check the original post-policy body only on Chat/Responses -> Claude routes.
// An explicit "none" must survive the intermediate protocol or fail clearly.
func convertClaudeBridgeRequest(req *apicompat.ResponsesRequest, body []byte) (*apicompat.AnthropicRequest, error) {
	if claude.ThinkingModelID(req.Model) == "" {
		return apicompat.ResponsesToAnthropicRequest(req)
	}
	// Chat's typed converter omits non-positive limits. Reject an explicit
	// invalid cap before that omission becomes the default Messages budget.
	if req.MaxOutputTokens == nil {
		for _, key := range []string{"max_completion_tokens", "max_tokens"} {
			if value := gjson.GetBytes(body, key); value.Type != gjson.Null {
				return nil, fmt.Errorf("%s must be a positive integer", key)
			}
		}
	}
	var effort string
	if req.Reasoning != nil {
		effort = req.Reasoning.Effort
	}
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort", "thinking.type"} {
		field := gjson.GetBytes(body, path)
		if field.Type != gjson.String || field.Str == "" {
			continue
		}
		value := strings.ToLower(strings.TrimSpace(field.Str))
		if path == "thinking.type" {
			if value != "disabled" {
				continue
			}
			value = "none"
		}
		if value != effort && (value == "none" || effort != "") {
			return nil, fmt.Errorf("%s conflicts with the converted reasoning effort; use reasoning.effort for Responses or reasoning_effort for Chat Completions", path)
		}
		if effort == "" {
			effort = value
		}
	}
	out, err := apicompat.ResponsesToAnthropicRequest(req)
	if err != nil {
		return nil, err
	}
	if err := applyClaudeSearchOptions(out, body, req.Tools); err != nil {
		return nil, err
	}
	return out, nil
}
