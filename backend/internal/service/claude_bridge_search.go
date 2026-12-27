package service

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/tidwall/gjson"
)

// Check the original input: adapting a Chat or Responses tool may drop its
// filters. Never broaden a restricted search into an unrestricted one.
func applyClaudeSearchOptions(out *apicompat.AnthropicRequest, body []byte, tools []apicompat.ResponsesTool) error {
	var mode string
	var domains []string
	read := func(options gjson.Result) error {
		if external := options.Get("external_web_access"); external.Type != gjson.Null && external.Type != gjson.True {
			return fmt.Errorf("external_web_access=false is unsupported by Claude web search")
		}
		filters := options.Get("filters")
		if filters.Type != gjson.Null {
			if !filters.IsObject() {
				return fmt.Errorf("web search filters must be an object")
			}
			for key := range filters.Map() {
				switch key {
				case "allowed_domains", "blocked_domains":
				default:
					return fmt.Errorf("unsupported Claude web search filter %q; use allowed_domains or blocked_domains", key)
				}
			}
		}
		for _, src := range []gjson.Result{filters, options} {
			for _, key := range []string{"allowed_domains", "blocked_domains"} {
				field := src.Get(key)
				if !field.Exists() {
					continue
				}
				if mode != "" {
					return fmt.Errorf("provide exactly one web search domain list, allowed_domains or blocked_domains")
				}
				mode = key
				if !field.IsArray() || len(field.Array()) == 0 {
					return fmt.Errorf("web search %s must be a non-empty array of domains", key)
				}
				for _, entry := range field.Array() {
					if entry.Type != gjson.String || strings.TrimSpace(entry.Str) == "" || strings.Contains(entry.Str, "://") {
						return fmt.Errorf("web search %s requires domain names without URL schemes", key)
					}
					domains = append(domains, entry.Str)
				}
			}
		}
		return nil
	}
	for _, tool := range gjson.GetBytes(body, "tools").Array() {
		kind := strings.ToLower(strings.TrimSpace(tool.Get("type").String()))
		if strings.HasPrefix(kind, "web_search") || kind == "google_search" {
			if err := read(tool); err != nil {
				return err
			}
		}
	}
	if opts := gjson.GetBytes(body, "web_search_options"); opts.IsObject() {
		if err := read(opts); err != nil {
			return err
		}
	}
	// Chat already flattened its nested approximate location into the
	// Responses shape. Only forward fields the caller explicitly supplied.
	var location json.RawMessage
	for _, tool := range tools {
		if !strings.HasPrefix(tool.Type, "web_search") && tool.Type != "google_search" {
			continue
		}
		raw := tool.UserLocation
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		if location != nil {
			return fmt.Errorf("use a single Claude web search location")
		}
		var v struct {
			Type     string `json:"type"`
			City     string `json:"city,omitempty"`
			Region   string `json:"region,omitempty"`
			Country  string `json:"country,omitempty"`
			Timezone string `json:"timezone,omitempty"`
		}
		if json.Unmarshal(raw, &v) != nil || v.Type != "approximate" ||
			(strings.TrimSpace(v.City) == "" && strings.TrimSpace(v.Region) == "" && strings.TrimSpace(v.Country) == "" && strings.TrimSpace(v.Timezone) == "") {
			return fmt.Errorf("web search user_location for Claude must use type approximate and provide city, region, country or timezone")
		}
		var err error
		location, err = json.Marshal(v)
		if err != nil {
			return fmt.Errorf("encode Claude web search location: %w", err)
		}
	}
	if mode == "" && location == nil {
		return nil
	}
	var search *apicompat.AnthropicTool
	for i := range out.Tools {
		if strings.HasPrefix(out.Tools[i].Type, "web_search_") {
			if search != nil {
				return fmt.Errorf("use a single Claude web search tool with domain filters or a location")
			}
			search = &out.Tools[i]
		}
	}
	if search == nil {
		return fmt.Errorf("web search options require a Claude web search tool")
	}
	search.UserLocation = location
	switch mode {
	case "allowed_domains":
		search.AllowedDomains = domains
	case "blocked_domains":
		search.BlockedDomains = domains
	}
	return nil
}
