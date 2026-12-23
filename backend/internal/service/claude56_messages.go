package service

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Both Messages and count_tokens must prepare the same per-account body before
// validation, including API key passthrough. Keep Bedrock's own mode handling.
func prepareAnthropicMessagesRequest(parsed *ParsedRequest, account *Account) error {
	if account == nil || account.Platform != PlatformAnthropic {
		return nil
	}
	model := parsed.Model
	if account.IsBedrock() {
		if resolved, ok := ResolveBedrockModelID(account, model); ok {
			model = resolved
		}
	} else if account.Type == AccountTypeAPIKey {
		model = account.GetMappedModel(model)
		if claude.Claude56ModelID(model) != "" {
			if err := normalizeClaude56Thinking(parsed); err != nil {
				return err
			}
		}
	}
	return validateClaude55Request(parsed.Body.Bytes(), model)
}

// Claude 5.6 cannot disable reasoning. For legacy clients that ask to turn it
// off, suppress the summary. Never expose a summary for an unknown display
// value. Leave absent display, valid modes, effort and signed history intact.
func normalizeClaude56Thinking(parsed *ParsedRequest) error {
	body := parsed.Body.Bytes()
	thinking := gjson.GetBytes(body, "thinking")
	if !thinking.IsObject() {
		return nil
	}
	raw := thinking.Raw
	switch thinking.Get("type").String() {
	case "adaptive":
		display := thinking.Get("display")
		if !display.Exists() || (display.Type == gjson.String && (display.Str == "summarized" || display.Str == "omitted")) {
			return nil
		}
	case "disabled":
		var err error
		raw, err = sjson.Set(raw, "type", "adaptive")
		if err != nil {
			return err
		}
	default:
		return nil
	}
	raw, err := sjson.Set(raw, "display", "omitted")
	if err != nil {
		return err
	}
	next, err := sjson.SetRawBytes(body, "thinking", []byte(raw))
	if err != nil {
		return err
	}
	return parsed.ReplaceBody(next)
}
