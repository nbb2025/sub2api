//go:build unit

package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// 覆盖完整的原生转发、报价、记账和余额扣减。所有上游响应和账本都是本地桩。
func TestGeminiNativeImageBilling(t *testing.T) {
	const model = "gemini-3-pro-image-preview"
	const one = `{"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}`
	const two = `{"fileData":{"mimeType":"image/png","fileUri":"gs://example.invalid/two"}}`
	const svg = `{"fileData":{"mimeType":"image/svg+xml","fileUri":"gs://example.invalid/svg"}}`
	const end = `,"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2}}`
	const start = `{"candidates":[{"content":{"parts":[`
	const finish = `]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["abc","abc","def"]}}]` + end
	const text = start + `{"text":"unable to draw"}` + finish
	const image = start + one + finish
	const safety = `{"candidates":[{"finishReason":"SAFETY"}]` + end
	const tokens = 3e-6 + 2*15e-6
	const price = 0.25
	const groupID int64 = 77
	frame := func(body string) string { return "data: " + body + "\n\n" }
	buffered := func(body string) string { return frame(`{"response":` + body + "}") }
	first := start + one + `]}}]}`
	for _, tc := range []struct {
		name, response                                          string
		stream, buffer, alias, mapped                           bool
		token, force, perRequest, defaultPrice, cheaperResponse bool
		wantCount                                               int
		wantCost                                                float64
	}{
		{name: "text only with search", response: text},
		{name: "safety", response: safety},
		{name: "prompt blocked", response: `{"promptFeedback":{"blockReason":"SAFETY"}` + end},
		{name: "no image", response: `{"candidates":[{"finishReason":"NO_IMAGE"}]` + end},
		{name: "no tokens safety", response: `{"candidates":[{"finishReason":"SAFETY"}]}`},
		{name: "empty body", response: ""},
		{name: "empty object", response: "{}"},
		{name: "empty array", response: "[]"},
		{name: "empty candidates", response: `{"candidates":[]}`},
		{name: "usage only", response: `{"usageMetadata":{"promptTokenCount":1}}`},
		{name: "thought only", response: start + `{"thought":true,"inlineData":{"mimeType":"image/png","data":"` + geminiTestPNG + `"}}` + finish},
		{name: "tool only", response: start + `{"functionCall":{"name":"draw","args":{}}}` + finish},
		{name: "invalid body keeps fallback", response: "{", wantCount: 1, wantCost: price},
		{name: "unknown format keeps fallback", response: `{"other":1}`, wantCount: 1, wantCost: price},
		{name: "image with search", response: image, wantCount: 1, wantCost: price},
		{name: "inline and referenced image", response: start + one + "," + two + finish, wantCount: 2, wantCost: 2 * price},
		{name: "svg with raster preview", response: start + one + "," + svg + finish, wantCount: 1, wantCost: price},
		{name: "svg only", response: start + svg + finish, wantCount: 1, wantCost: price},
		{name: "no image stream", stream: true, response: frame(text) + frame(safety)},
		{name: "incremental frames keep maximum", stream: true, response: frame(first) + frame(start+two+finish), wantCount: 1, wantCost: price},
		{name: "cumulative frames", stream: true, response: frame(first) + frame(start+one+","+two+finish), wantCount: 2, wantCost: 2 * price},
		{name: "repeated frames", stream: true, response: frame(first) + frame(image), wantCount: 1, wantCost: price},
		{name: "no raw event keeps fallback", buffer: true, response: frame("[DONE]"), wantCount: 1, wantCost: price},
		{name: "buffered refusal", buffer: true, response: buffered(safety)},
		{name: "buffered early image lost on merge keeps fallback", buffer: true, response: buffered(first) + buffered(text), wantCount: 1, wantCost: price},
		{name: "alias billed per image", alias: true, response: safety},
		{name: "mapped image model", mapped: true, response: text},
		{name: "alias keeps delivered image", alias: true, response: geminiImageResponse(one), wantCount: 1, wantCost: price},
		{name: "force group image pricing over tokens", token: true, force: true, response: text},
		{name: "force group image pricing for actual image", token: true, force: true, response: image, wantCount: 1, wantCost: price},
		{name: "no extra search or image fee on tokens", token: true, response: text, wantCost: tokens},
		{name: "token image model keeps original rate", token: true, cheaperResponse: true, response: `{"modelVersion":"gemini-3-cheaper",` + text[1:], wantCost: tokens},
		{name: "image on token pricing", token: true, response: image, wantCount: 1, wantCost: tokens},
		{name: "per request image price", perRequest: true, response: safety},
		{name: "default image price", defaultPrice: true, response: safety},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := geminiSignalTestAccount()
			requested := model
			if tc.alias || tc.mapped {
				requested = "custom-renderer"
				if tc.mapped {
					account.Credentials["model_mapping"] = map[string]any{requested: model}
				}
			}
			action, contentType := "generateContent", "application/json"
			if tc.stream {
				action = "streamGenerateContent"
			}
			if tc.stream || tc.buffer {
				contentType = "text/event-stream"
			}
			upstream := newGeminiSignalService(contentType, tc.response)
			if tc.buffer {
				account.Type = AccountTypeOAuth
				account.Credentials["project_id"] = "test-project"
				account.Credentials["access_token"] = "test-token"
				upstream.tokenProvider = &GeminiTokenProvider{}
			}
			group := &Group{ID: groupID, Platform: PlatformGemini, Status: StatusActive, Hydrated: true, AllowImageGeneration: true,
				ImageCountBilling: tc.force, RateMultiplier: 1, SearchPricePer1k: testPtrFloat64(14)}
			if tc.force {
				group.ImagePrice1K = testPtrFloat64(price)
			}
			if tc.perRequest {
				group.ModelPricing = []ChannelModelPricing{{Models: []string{requested}, BillingMode: BillingModePerRequest, PerRequestPrice: testPtrFloat64(price)}}
			}
			key := &APIKey{ID: 10, GroupID: i64p(groupID), Group: group}
			body := []byte(`{"contents":[{"role":"user","parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["IMAGE"],"imageConfig":{"imageSize":"1K"}},"tools":[{"googleSearch":{}}]}`)
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1beta/models/"+requested+":"+action, body)
			c.Set("api_key", key)
			result, err := upstream.ForwardNative(t.Context(), c, account, requested, action, tc.stream, body)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, tc.wantCount, result.ImageCount)
			if tc.mapped {
				require.Equal(t, model, result.UpstreamModel)
			}
			require.Equal(t, !tc.alias || tc.wantCount > 0, result.ImageEndpoint)
			require.Zero(t, result.geminiGroundingQueryCount)
			logs := &openAIRecordUsageLogRepoStub{inserted: true}
			users := &openAIRecordUsageUserRepoStub{}
			svc := newGatewayRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{})
			if tc.token {
				svc.resolver = newOpenAITokenImageChannelPricingResolverForTest(t, groupID, requested)
			} else if !tc.defaultPrice {
				svc.resolver = newOpenAIImageChannelPricingResolverForTest(t, groupID, requested, price)
			}
			in := &RecordUsageInput{Result: result, APIKey: key, User: &User{ID: 20}, Account: account}
			if tc.cheaperResponse {
				require.Equal(t, "gemini-3-cheaper", result.UpstreamResponseModel)
				in.BillingModelSource = BillingModelSourceResponse
				group.ModelPricing = append(group.ModelPricing, ChannelModelPricing{
					Models: []string{"gemini-3-cheaper"}, BillingMode: BillingModeToken,
					InputPrice: testPtrFloat64(1e-6), OutputPrice: testPtrFloat64(2e-6),
				})
			}
			require.InDelta(t, tc.wantCost, svc.QuoteUsageCost(t.Context(), in), 1e-12)
			require.NoError(t, svc.RecordUsage(t.Context(), in))
			require.NotNil(t, logs.lastLog)
			require.Equal(t, tc.wantCount, logs.lastLog.ImageCount)
			require.NotNil(t, logs.lastLog.BillingMode)
			if tc.token && !tc.force {
				require.Equal(t, string(BillingModeToken), *logs.lastLog.BillingMode)
			} else {
				require.Equal(t, string(BillingModeImage), *logs.lastLog.BillingMode)
				require.Zero(t, logs.lastLog.InputCost)
				require.Zero(t, logs.lastLog.OutputCost)
			}
			require.InDelta(t, tc.wantCost, logs.lastLog.TotalCost, 1e-12)
			require.InDelta(t, tc.wantCost, logs.lastLog.ActualCost, 1e-12)
			require.InDelta(t, tc.wantCost, users.lastAmount, 1e-12)
			if tc.wantCost == 0 {
				require.Zero(t, users.deductCalls)
			} else {
				require.Equal(t, 1, users.deductCalls)
			}
		})
	}
}
