package service

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Both Messages and count_tokens must prepare the same per-account body before
// validation, including API key passthrough. Keep Bedrock's own mode handling.
func (s *GatewayService) prepareAnthropicMessagesRequest(ctx context.Context, parsed *ParsedRequest, account *Account) error {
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
		if claude.Claude56ModelID(model) != "" && s.settingService != nil {
			if err := s.settingService.normalizeClaude56Thinking(ctx, parsed); err != nil {
				return err
			}
		}
	}
	return validateClaude55Request(parsed.Body.Bytes(), model)
}

// Only consult the settings store for a legacy request. A failed read must
// never opt someone into reasoning or change how the summary is displayed.
func (s *SettingService) normalizeClaude56Thinking(ctx context.Context, parsed *ParsedRequest) error {
	body := parsed.Body.Bytes()
	thinking := gjson.GetBytes(body, "thinking")
	if !thinking.IsObject() {
		return nil
	}
	raw := thinking.Raw
	mode := thinking.Get("type").String()
	if mode == "adaptive" {
		display := thinking.Get("display")
		// The provider checks the beta headers for updates and titles. Do not fabricate it
		// or replace a supported display mode with a hidden summary.
		if !display.Exists() {
			return nil
		}
		if display.Type == gjson.String {
			switch display.Str {
			case "summarized", "omitted", "updates", "titles":
				return nil
			}
		}
	} else if mode != "disabled" {
		return nil
	}
	settings, err := s.GetClaude56ThinkingSettings(ctx)
	if err != nil {
		return nil
	}
	if mode == "disabled" {
		if !settings.ConvertDisabled {
			return nil
		}
		raw, err = sjson.Set(raw, "type", "adaptive")
		if err != nil {
			return err
		}
	} else if !settings.RepairDisplay {
		return nil
	}
	raw, err = sjson.Set(raw, "display", "omitted")
	if err != nil {
		return err
	}
	next, err := sjson.SetRawBytes(body, "thinking", []byte(raw))
	if err != nil {
		return err
	}
	return parsed.ReplaceBody(next)
}
