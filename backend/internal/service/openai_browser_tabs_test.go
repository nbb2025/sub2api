package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeCodexBrowserTabsMatchesAmbientContext(t *testing.T) {
	const item = `{"type":"function_call_output","namespace":"agent","name":"browser_tabs","output":"<in-app-browser-context source=\"ambient-ui-state\">Browser fixture</in-app-browser-context>"}`
	wrap := func(raw string) []byte { return []byte(`{"input":[` + raw + `]}`) }

	normalized, changed := normalizeCodexBridgeContext(wrap(item))
	require.True(t, changed)
	again, changed := normalizeCodexBridgeContext(normalized)
	require.False(t, changed)
	require.Equal(t, normalized, again)

	blankID := strings.Replace(item, `"name":"browser_tabs"`, `"name":"browser_tabs","call_id":" "`, 1)
	got, changed := normalizeCodexBridgeContext(wrap(blankID))
	require.True(t, changed)
	require.Equal(t, normalized, got)

	for _, test := range []struct {
		name   string
		before string
		after  string
	}{
		{"real call ID", `"name":"browser_tabs"`, `"name":"browser_tabs","call_id":"call_real"`},
		{"case-variant call ID", `"name":"browser_tabs"`, `"name":"browser_tabs","CALL_ID":"call_real"`},
		{"ambiguous call ID", `"name":"browser_tabs"`, `"name":"browser_tabs","call_id":"call_real","CALL_ID":""`},
		{"null call ID", `"name":"browser_tabs"`, `"name":"browser_tabs","call_id":null`},
		{"duplicate namespace", `"namespace":"agent"`, `"namespace":"agent","namespace":"other"`},
		{"case-variant namespace", `"namespace":"agent"`, `"Namespace":"agent"`},
		{"other namespace", `"namespace":"agent"`, `"namespace":"other"`},
		{"other source", "ambient-ui-state", "other-source"},
		{"empty snapshot", "Browser fixture", " "},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := wrap(strings.Replace(item, test.before, test.after, 1))
			got, changed := normalizeCodexBridgeContext(body)
			require.False(t, changed)
			require.Equal(t, body, got)
		})
	}
}

func TestCodexBridgeContextPreservesToolResults(t *testing.T) {
	body := []byte(`{"input":[
		{"type":"function_call_output","namespace":"agent","name":"other_context","output":"workspace"},
		{"type":"function_call_output","namespace":"agent","name":"terminal_info","call_id":"call_real","output":"ok"},
		{"type":"function_call_output","namespace":"agent","name":"terminal_info","CALL_ID":"call_ambiguous","output":"untouched"}
	]}`)
	got, changed := normalizeCodexBridgeContext(body)
	require.True(t, changed)
	require.JSONEq(t, `{"input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"<external_other_context>workspace</external_other_context>"}]},
		{"type":"function_call_output","namespace":"agent","name":"terminal_info","call_id":"call_real","output":"ok"},
		{"type":"function_call_output","namespace":"agent","name":"terminal_info","CALL_ID":"call_ambiguous","output":"untouched"}
	]}`, string(got))
}
