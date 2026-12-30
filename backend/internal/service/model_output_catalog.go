package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
)

// This is public model metadata only. Never send user, group or account
// data to the registry. Only the main server starts the refresh worker.
const (
	modelsDevBodyLimit = 24 << 20
	modelsDevRetry     = 15 * time.Minute
	modelsDevMaxAge    = 7 * 24 * time.Hour
)

type outputSnapshot struct {
	limits  map[string]int
	expires time.Time
}

type outputRegistry struct {
	current atomic.Pointer[outputSnapshot]
}

var publicOutputLimits outputRegistry

// StartModelsDevOutputSync refreshes in the background. An outage never
// delays a model request or startup. The returned function joins the worker.
func StartModelsDevOutputSync() func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if err := publicOutputLimits.sync(ctx); err != nil {
					if ctx.Err() == nil {
						slog.Warn("models.dev output refresh failed", "error", err)
					}
					timer.Reset(modelsDevRetry)
				} else {
					timer.Reset(modelsDevRegistryTTL)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (r *outputRegistry) sync(ctx context.Context) error {
	client, err := httpclient.GetClient(httpclient.Options{Timeout: 25 * time.Second, ValidateResolvedIP: true})
	if err != nil {
		return err
	}
	// Use the shared transport, without mutating its redirect policy.
	isolated := &http.Client{Transport: client.Transport, Timeout: client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return r.fetch(ctx, isolated)
}

func (r *outputRegistry) fetch(ctx context.Context, client *http.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsDevRegistryURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("registry status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsDevBodyLimit+1))
	if err != nil {
		return err
	}
	if len(body) > modelsDevBodyLimit {
		return fmt.Errorf("registry response exceeds %d bytes", modelsDevBodyLimit)
	}
	limits, err := parseOutputCatalog(body)
	if err != nil {
		return err
	}
	r.current.Store(&outputSnapshot{limits: limits, expires: time.Now().Add(modelsDevMaxAge)})
	slog.Info("models.dev output limits updated", "models", len(limits))
	return nil
}

// Match exact first-party IDs only. A reseller's copy, a different version,
// a multimodal generator and a context window are not output limits.
func parseOutputCatalog(body []byte) (map[string]int, error) {
	var registry map[string]json.RawMessage
	if err := json.Unmarshal(body, &registry); err != nil {
		return nil, fmt.Errorf("decode output catalog: %w", err)
	}
	out := make(map[string]int)
	for _, vendor := range []string{"anthropic", "google", "openai", "xai", "deepseek", "moonshotai", "zai", "minimax", "xiaomi", "alibaba"} {
		var provider struct {
			ID     string                     `json:"id"`
			Models map[string]json.RawMessage `json:"models"`
		}
		if data := registry[vendor]; len(data) > 0 && json.Unmarshal(data, &provider) == nil && provider.ID == vendor {
			before := len(out)
			for id, value := range provider.Models {
				key := strings.ToLower(id)
				if len(key) > 256 || outputVendor(key) != vendor {
					continue
				}
				var entry struct {
					ID         string              `json:"id"`
					Limit      modelsDevLimit      `json:"limit"`
					Modalities modelsDevModalities `json:"modalities"`
					Status     string              `json:"status"`
				}
				if json.Unmarshal(value, &entry) != nil || entry.ID != id || entry.Status == "deprecated" ||
					!slices.Equal(entry.Modalities.Output, []string{"text"}) ||
					entry.Limit.Output <= 0 || entry.Limit.Output > entry.Limit.Context || entry.Limit.Output > 1<<20 {
					continue
				}
				if n, ok := out[key]; ok && n != int(entry.Limit.Output) {
					return nil, fmt.Errorf("ambiguous model in %s output catalog", vendor)
				}
				out[key] = int(entry.Limit.Output)
			}
			if len(out) > before {
				continue
			}
		}
		// A syntactically valid error or partial document must not evict
		// a working snapshot. The smaller providers may be absent.
		if vendor == "anthropic" || vendor == "google" || vendor == "openai" {
			return nil, fmt.Errorf("no valid %s output limits", vendor)
		}
	}
	return out, nil
}

func outputVendor(id string) string {
	switch {
	case strings.HasPrefix(id, "claude-"):
		return "anthropic"
	case strings.HasPrefix(id, "gemini-"), strings.HasPrefix(id, "gemma-"):
		return "google"
	case strings.HasPrefix(id, "gpt-"), strings.HasPrefix(id, "chatgpt-"), strings.HasPrefix(id, "codex-"), id == "o1", id == "o3", id == "o4", strings.HasPrefix(id, "o1-"), strings.HasPrefix(id, "o3-"), strings.HasPrefix(id, "o4-"):
		return "openai"
	case strings.HasPrefix(id, "grok-"):
		return "xai"
	case strings.HasPrefix(id, "deepseek-"):
		return "deepseek"
	case strings.HasPrefix(id, "kimi-"), strings.HasPrefix(id, "moonshot-"):
		return "moonshotai"
	case strings.HasPrefix(id, "glm-"):
		return "zai"
	case strings.HasPrefix(id, "minimax-"):
		return "minimax"
	case strings.HasPrefix(id, "mimo-"):
		return "xiaomi"
	case strings.HasPrefix(id, "qwen"):
		return "alibaba"
	}
	return ""
}

// CatalogOutputTokens returns zero when no trusted output ceiling is known.
// Callers must omit the field or use their protocol's fallback in that case.
func CatalogOutputTokens(id string) int {
	table := publicOutputLimits.current.Load()
	if table == nil || !time.Now().Before(table.expires) {
		return 0
	}
	return table.limits[strings.ToLower(strings.TrimSpace(id))]
}
