package handler

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestModelsDevOutputListing(t *testing.T) {
	for _, models := range []any{
		[]openai.Model{{ID: "model-a", Object: "model"}, {ID: "unknown"}},
		[]claude.Model{{ID: "model-a", Type: "model"}, {ID: "unknown"}},
		[]geminicli.Model{{ID: "model-a", Type: "model"}, {ID: "unknown"}},
	} {
		before, err := json.Marshal(models)
		require.NoError(t, err)
		out := modelListWithCapabilities(models, nil, map[string]bool{"model-a": true}, func(id string) int {
			if id == "model-a" {
				return 65536
			}
			return 0
		})
		data, err := json.Marshal(out)
		require.NoError(t, err)
		require.Len(t, gjson.ParseBytes(data).Array(), 2)
		require.Equal(t, "model-a", gjson.GetBytes(data, "0.id").String())
		require.Equal(t, int64(65536), gjson.GetBytes(data, "0.max_output_tokens").Int())
		require.False(t, gjson.GetBytes(data, "1.max_output_tokens").Exists())
		if _, ok := models.([]openai.Model); ok {
			require.True(t, gjson.GetBytes(data, "0.supports_persistent").Bool())
		}
		after, err := json.Marshal(models)
		require.NoError(t, err)
		require.JSONEq(t, string(before), string(after))
	}
}
