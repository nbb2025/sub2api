package service

import (
	"encoding/json"
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
)

// Match only published Pro names and snapshots. Do not infer Pro
// capabilities from the prefix of ordinary GPTs or custom aliases.
func gptProCatalogLevels(model string) []string {
	return gptProLevelsByID(canonicalizeOpenAIModelAliasSpelling(model))
}

func gptProLevelsByID(id string) []string {
	switch id {
	case "gpt-5-pro", "gpt-5-pro-2025-10-06":
		return []string{"high"}
	case "gpt-5.2-pro", "gpt-5.2-pro-2025-12-11",
		"gpt-5.4-pro", "gpt-5.4-pro-2026-03-05",
		"gpt-5.5-pro", "gpt-5.5-pro-2026-04-23":
		return []string{"medium", "high", "xhigh"}
	}
	return nil
}

// CatalogThinkingLevels returns nil for models outside this catalog override.
// A non-nil empty list is intentional: clients must not infer additional
// efforts when a route allows only the provider default.
func CatalogThinkingLevels(model string, group *Group) []string {
	var levels []string
	if id := claude.Claude56ModelID(normalizeClaudeCodeLongContextModel(model)); id != "" {
		levels = claude.EffortLevelsForModel(id)
	} else if levels = gptProCatalogLevels(model); levels == nil {
		return nil
	}
	return filterGroupThinkingLevels(levels, normalizeClaudeCodeLongContextModel(model), group)
}

func filterGroupThinkingLevels(levels []string, model string, group *Group) []string {
	if group == nil || (group.MaxReasoningEffort == "" && len(group.ReasoningEffortMappings) == 0) {
		return levels
	}
	maxRank, limited := reasoningEffortRank(group.MaxReasoningEffort)
	return slices.DeleteFunc(levels, func(level string) bool {
		if rank, ok := reasoningEffortRank(level); ok && limited && rank > maxRank {
			return true
		}
		mapped, ok := mapReasoningEffort(level, group.ReasoningEffortMappings, model)
		if !ok {
			return false
		}
		rank, known := reasoningEffortRank(mapped)
		return isReasoningEffortMappingDeny(mapped) || (known && limited && rank > maxRank)
	})
}

// Account-level metadata is cached before public aliasing. Keep any narrower
// declaration (including an explicit empty array) without disclosing the
// remainder of a private Codex manifest.
func upstreamThinkingLevels(id string, entry map[string]json.RawMessage) []string {
	levels := CatalogThinkingLevels(id, nil)
	if levels == nil {
		return nil
	}
	if string(entry["reasoning"]) == "false" || string(entry["supports_thinking"]) == "false" {
		return []string{}
	}
	for _, field := range []string{"thinking_levels", "supported_reasoning_levels"} {
		var declared []json.RawMessage
		if raw := entry[field]; len(raw) > 0 && json.Unmarshal(raw, &declared) == nil && declared != nil {
			levels = intersectOrderedStrings(levels, reasoningLevelsFromRawEntries(declared))
		}
	}
	return levels
}

func catalogDefaultEffort(target string, levels []string, current string) string {
	if len(levels) == 0 {
		return ""
	}
	if slices.Contains(levels, current) {
		return current
	}
	preferred := "medium"
	switch canonicalizeOpenAIModelAliasSpelling(target) {
	case "gpt-5.5-pro", "gpt-5.5-pro-2026-04-23":
		preferred = "high"
	}
	if slices.Contains(levels, preferred) {
		return preferred
	}
	return levels[0]
}

// Codex modes are not public Responses efforts. For a bounded group,
// Ultra uses the manifest's multi-agent effort, and Persistent is above
// every fixed ceiling. Never advertise either as a public effort.
func boundedGPTCodexLevels(target string, group *Group) bool {
	return group != nil && (group.MaxReasoningEffort != "" || len(group.ReasoningEffortMappings) > 0) &&
		isOpenAICodexReasoningGPTModel(target)
}

func filterCodexGroupLevels(levels []string, slug, multiAgentEffort string, group *Group) []string {
	_, limited := reasoningEffortRank(group.MaxReasoningEffort)
	return slices.DeleteFunc(levels, func(level string) bool {
		switch level {
		case "persistent", "disabled":
			return limited
		case "ultra":
			if _, known := reasoningEffortRank(multiAgentEffort); !known {
				return limited
			}
			level = multiAgentEffort
		}
		return len(filterGroupThinkingLevels([]string{level}, slug, group)) == 0
	})
}

// Apply caps after synchronized metadata, which can be narrower than the
// official model or contain an invalid level from a generic GPT template.
func limitConfiguredThinkingLevels(d *configuredCodexModelDescriptor, target string, group *Group) {
	allowed := CatalogThinkingLevels(target, nil)
	if allowed != nil {
		allowed = filterGroupThinkingLevels(allowed, d.Slug, group)
	} else if boundedGPTCodexLevels(target, group) {
		for _, level := range d.SupportedReasoningLevels {
			allowed = append(allowed, level.Effort)
		}
		var multi string
		if d.MultiAgentReasoningEffort != nil {
			multi = *d.MultiAgentReasoningEffort
		}
		allowed = filterCodexGroupLevels(allowed, d.Slug, multi, group)
	} else {
		return
	}
	d.SupportedReasoningLevels = slices.DeleteFunc(d.SupportedReasoningLevels, func(level configuredCodexReasoningLevel) bool {
		return !slices.Contains(allowed, level.Effort)
	})
	levels := make([]string, 0, len(d.SupportedReasoningLevels))
	for _, level := range d.SupportedReasoningLevels {
		levels = append(levels, level.Effort)
	}
	var current string
	if d.DefaultReasoningLevel != nil {
		current = *d.DefaultReasoningLevel
	}
	if value := catalogDefaultEffort(target, levels, current); value != "" {
		d.DefaultReasoningLevel = &value
	} else {
		d.DefaultReasoningLevel = nil
	}
}

// Public names are used for group policy, while the actual target determines
// capabilities. Preserve extension fields and descriptions on upstream entries.
func limitPublicThinkingLevels(entry map[string]json.RawMessage, id, target string, group *Group, codex bool) bool {
	levels := upstreamThinkingLevels(target, entry)
	if levels != nil {
		levels = filterGroupThinkingLevels(levels, id, group)
	} else if codex && boundedGPTCodexLevels(target, group) {
		var declared []json.RawMessage
		if json.Unmarshal(entry["supported_reasoning_levels"], &declared) != nil || declared == nil {
			return false
		}
		var multi string
		_ = json.Unmarshal(entry["multi_agent_reasoning_effort"], &multi)
		levels = filterCodexGroupLevels(reasoningLevelsFromRawEntries(declared), id, multi, group)
	} else {
		return false
	}
	if !codex {
		var previous []string
		if json.Unmarshal(entry["thinking_levels"], &previous) == nil && previous != nil && slices.Equal(levels, previous) {
			return false
		}
		entry["thinking_levels"], _ = json.Marshal(levels)
		return true
	}
	var previous []json.RawMessage
	if json.Unmarshal(entry["supported_reasoning_levels"], &previous) != nil || previous == nil {
		return false
	}
	kept := slices.DeleteFunc(slices.Clone(previous), func(raw json.RawMessage) bool {
		values := reasoningLevelsFromRawEntries([]json.RawMessage{raw})
		return len(values) == 0 || !slices.Contains(levels, values[0])
	})
	var current string
	_ = json.Unmarshal(entry["default_reasoning_level"], &current)
	next := catalogDefaultEffort(target, levels, current)
	if len(kept) == len(previous) && next == current {
		return false
	}
	entry["supported_reasoning_levels"], _ = json.Marshal(kept)
	if next == "" {
		delete(entry, "default_reasoning_level")
	} else {
		entry["default_reasoning_level"], _ = json.Marshal(next)
	}
	return true
}
