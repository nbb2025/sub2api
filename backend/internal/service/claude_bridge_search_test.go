package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaudeBridgeWebSearchDomainFilters(t *testing.T) {
	for _, tc := range []struct {
		fields, path string
	}{
		{`"tools":[{"type":"web_search","filters":{"allowed_domains":["example.com","example.org/docs"]}}]`, "allowed_domains"},
		{`"tools":[{"type":"web_search_preview","blocked_domains":["example.com","example.org/docs"]}]`, "blocked_domains"},
		{`"web_search_options":{"filters":{"allowed_domains":["example.com","example.org/docs"]}}`, "allowed_domains"},
	} {
		req := &apicompat.ResponsesRequest{Input: json.RawMessage(`"hi"`), Model: "claude-sonnet-5-6", Tools: []apicompat.ResponsesTool{{Type: "function", Name: "look_up"}, {Type: "web_search"}}}
		out, err := convertClaudeBridgeRequest(nil, req, []byte(`{`+tc.fields+`}`))
		require.NoError(t, err)
		raw, err := json.Marshal(out)
		require.NoError(t, err)
		require.Equal(t, "web_search_20250305", gjson.GetBytes(raw, "tools.1.type").Str)
		require.False(t, gjson.GetBytes(raw, "tools.0."+tc.path).Exists())
		require.JSONEq(t, `["example.com","example.org/docs"]`, gjson.GetBytes(raw, "tools.1."+tc.path).Raw)
	}
	for _, part := range []string{
		`"allowed_domains":[]`, `"allowed_domains":null`, `"blocked_domains":"example.com"`,
		`"filters":{"allowed_domains":["https://example.com"]}`, `"external_web_access":false`,
		`"filters":{"allowed_domains":["example.com"],"blocked_domains":["example.org"]}`,
		`"filters":{"bogus":["example.com"]}`,
	} {
		req := &apicompat.ResponsesRequest{Input: json.RawMessage(`"hi"`), Model: "claude-opus-4-8", Tools: []apicompat.ResponsesTool{{Type: "web_search"}}}
		out, err := convertClaudeBridgeRequest(nil, req, []byte(`{"tools":[{"type":"web_search",`+part+`}]}`))
		require.ErrorContains(t, err, "web search", part)
		require.Nil(t, out)
	}
}

func TestClaudeBridgeWebSearchExplicitLocationOnly(t *testing.T) {
	const flat = `{"type":"approximate","city":"Paris","region":"IDF","country":"FR","timezone":"Europe/Paris"}`
	for _, chat := range []bool{true, false} {
		var req apicompat.ResponsesRequest
		body := []byte(`{"model":"claude-sonnet-5-6","input":"hi","tools":[{"type":"web_search","filters":{"allowed_domains":["example.org"]},"user_location":` + flat + `}]}`)
		if chat {
			body = []byte(`{"model":"claude-sonnet-5-6","messages":[{"role":"user","content":"hi"}],"web_search_options":{"filters":{"allowed_domains":["example.org"]},"user_location":{"type":"approximate","approximate":{"city":"Paris","region":"IDF","country":"FR","timezone":"Europe/Paris","other":"never forward"}}}}`)
			var cc apicompat.ChatCompletionsRequest
			require.NoError(t, json.Unmarshal(body, &cc))
			converted, err := apicompat.ChatCompletionsToResponses(&cc)
			require.NoError(t, err)
			req = *converted
		} else {
			require.NoError(t, json.Unmarshal(body, &req))
		}
		out, err := convertClaudeBridgeRequest(nil, &req, body)
		require.NoError(t, err)
		require.Len(t, out.Tools, 1)
		require.JSONEq(t, flat, string(out.Tools[0].UserLocation))
		require.Equal(t, []string{"example.org"}, out.Tools[0].AllowedDomains)
	}
	for _, raw := range []string{`null`, `{"type":"precise","latitude":1}`, `{"type":"approximate"}`, `{"type":"approximate","city":123}`} {
		var req apicompat.ResponsesRequest
		body := []byte(`{"model":"claude-opus-5-6","input":"hi","tools":[{"type":"web_search","user_location":` + raw + `}]}`)
		require.NoError(t, json.Unmarshal(body, &req))
		out, err := convertClaudeBridgeRequest(nil, &req, body)
		if raw == "null" {
			require.NoError(t, err)
			require.Empty(t, out.Tools[0].UserLocation)
		} else {
			require.ErrorContains(t, err, "user_location")
			require.Nil(t, out)
		}
	}
}
