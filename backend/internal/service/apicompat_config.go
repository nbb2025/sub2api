package service

import (
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

func configuredMinOutputTokens(cfg *config.Config) int {
	if cfg != nil && cfg.Gateway.MinOutputTokens >= 16 {
		return cfg.Gateway.MinOutputTokens
	}
	return apicompat.DefaultMinMaxOutputTokens
}

func chatCompletionsToResponses(cfg *config.Config, req *apicompat.ChatCompletionsRequest) (*apicompat.ResponsesRequest, error) {
	return apicompat.ChatCompletionsToResponsesWithMinOutputTokens(req, configuredMinOutputTokens(cfg))
}

// For Claude, Responses is only an intermediate representation. Applying the
// OpenAI floor here would silently raise the caller's Messages output limit.
func chatCompletionsForAnthropic(cfg *config.Config, req *apicompat.ChatCompletionsRequest, model string) (*apicompat.ResponsesRequest, error) {
	minOutputTokens := configuredMinOutputTokens(cfg)
	if isClaudeOutputTarget(model) {
		minOutputTokens = 1
	}
	return apicompat.ChatCompletionsToResponsesWithOptions(req, apicompat.ChatCompletionsToResponsesOptions{
		MinOutputTokens:         minOutputTokens,
		ReplayAnthropicThinking: chatReplaysAnthropicThinking(model),
	})
}
