//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHFsyVideoRequestMediaConstraints(t *testing.T) {
	for _, body := range []string{
		`{"model":"sd-2.5-1080","prompt":"start and end","duration":30,"start_image_url":"https://cdn.example/a.png","end_image_url":"https://cdn.example/b.png"}`,
		`{"model":"sd-2.5-flash-480","prompt":"leaf","duration":4,"orientation":"landscape","ratio":"1:1"}`,
		`{"model":"sd-2.5-1080","prompt":"@video1","duration":4,"orientation":"landscape","videos":["https://cdn.example/a.mp4"]}`,
		`{"model":"sd-2-fast-480","prompt":"street","duration":5,"orientation":"landscape","ratio":"21:9"}`,
		`{"model":"sd-2-vip","prompt":"参考 @图片1 和 @音频1","duration":5,"orientation":"portrait","images":["https://cdn.example/a.png"],"audios":["https://cdn.example/a.mp3"]}`,
		`{"model":"sd-2-vip-720","prompt":"@1","duration":5,"orientation":"portrait","images":["https://cdn.example/a.png"]}`,
		`{"model":"minimax-h3","prompt":"@image1 rabbit","duration":5,"orientation":"portrait","images":["https://cdn.example/a.png"]}`,
	} {
		req, err := ParseHFsyVideoRequest([]byte(body))
		require.NoError(t, err, body)
		require.NoError(t, req.ValidateUpstreamModel(req.Model), body)
	}
	for _, body := range []string{
		`{"model":"sd-2.5-1080","prompt":"x","duration":31,"orientation":"landscape"}`,
		`{"model":"sd-2.5-720","prompt":"x","duration":4,"end_image_url":"https://cdn.example/a.png"}`,
		`{"model":"sd-2.5-480","prompt":"x","duration":4,"orientation":"portrait","start_image_url":"https://cdn.example/a.png"}`,
		`{"model":"sd-2.5-480","prompt":"x","duration":4,"images":[],"start_image_url":"https://cdn.example/a.png"}`,
		`{"model":"sd-2-fast-480","prompt":"street","duration":3,"orientation":"landscape","ratio":"21:9"}`,
		`{"model":"sd-2-fast-720","prompt":"street","duration":3,"orientation":"landscape"}`,
		`{"model":"sd-2-vip-480","prompt":"street","duration":3,"orientation":"landscape"}`,
		`{"model":"sd-2-mini-480","prompt":"@video1","duration":5,"orientation":"landscape","videos":["https://cdn.example/a.mp4"]}`,
		`{"model":"sd-2.5-480","prompt":"wide","duration":5,"orientation":"landscape","ratio":"32:9"}`,
		`{"model":"sd-2.5-1080","prompt":"@image2","duration":4,"orientation":"landscape","images":["https://cdn.example/a.png"]}`,
		`{"model":"minimax-h3","prompt":"x","duration":4,"orientation":"landscape","images":["https://cdn.example/a.png"]}`,
		`{"model":"minimax-h3","prompt":"x","duration":5,"orientation":"landscape","images":["https://cdn.example/a.png"],"videos":["https://cdn.example/a.mp4"]}`,
		`{"model":"minimax-h3","prompt":"@图片2","duration":5,"orientation":"landscape","images":["https://cdn.example/a.png"]}`,
		`{"model":"video-alias","prompt":"x","duration":5,"orientation":"landscape","audios":["data:audio/wav;base64,AA=="]}`,
		`{"model":"video-alias","prompt":"x","duration":5,"orientation":"landscape","images":["http://169.254.169.254/example"]}`,
		`{"model":"video-alias","model":"minimax-h3","prompt":"x","duration":5,"orientation":"landscape"}`,
	} {
		req, err := ParseHFsyVideoRequest([]byte(body))
		if err == nil {
			err = req.ValidateUpstreamModel(req.Model)
		}
		require.Error(t, err, body)
	}
	require.Empty(t, HFsyVideoTaskKey("../task"))
	require.Equal(t, "hfsyapi:task_1", HFsyVideoTaskKey("task_1"))
}

func TestHFsyVideoPreservesNativeOptionsWhenMappingModel(t *testing.T) {
	raw := []byte(`{ "model":"my-h3","prompt":"rabbit","duration":5,"orientation":"landscape","images":["https://cdn.example/ref.png"],"size":"large","watermark":false,"supplier_option":{"enabled":true}}`)
	input, err := ParseHFsyVideoRequest(raw)
	require.NoError(t, err)
	require.NoError(t, input.ValidateUpstreamModel("minimax-h3"))
	same, err := input.upstreamBody("my-h3")
	require.NoError(t, err)
	require.Equal(t, raw, same)
	mapped, err := input.upstreamBody("minimax-h3")
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"minimax-h3","prompt":"rabbit","duration":5,"orientation":"landscape","images":["https://cdn.example/ref.png"],"size":"large","watermark":false,"supplier_option":{"enabled":true}}`, string(mapped))
	_, err = ParseHFsyVideoRequest([]byte(`{"model":"my-h3","api_key":"credential"}`))
	require.ErrorContains(t, err, "Authorization")
}

func TestHFsyVideoModelBounds(t *testing.T) {
	for _, family := range []struct {
		ids                           []string
		min, max, image, video, audio int
	}{
		{[]string{"sd-2.5-480", "sd-2.5-720", "sd-2.5-1080"}, 4, 30, 30, 10, 10},
		{[]string{"sd-2.5-4k"}, 4, 30, 30, 10, 10},
		{[]string{"sd-2.5-flash-480", "sd-2.5-flash-720", "sd-2.5-flash-720-fixed"}, 4, 30, 10, 5, 5},
		{[]string{"sd-2-fast-480", "sd-2-fast-720", "sd-2-mini-480", "sd-2-mini-720", "sd-2-vip-480", "sd-2-vip-720"}, 4, 15, 9, 3, 3},
		{[]string{"sd-2-vip"}, 5, 15, 9, 3, 3},
		{[]string{"sd-2-vip-1080", "sd-2-vip-4k"}, 4, 15, 9, 3, 3},
		{[]string{"minimax-h3"}, 5, 15, 9, 0, 3},
	} {
		for _, id := range family.ids {
			t.Run(id, func(t *testing.T) {
				req := HFsyVideoRequest{Model: id, Prompt: "@image1", Orientation: "landscape", Duration: family.min}
				req.Images = make([]string, family.image)
				if family.video > 0 {
					req.Videos = make([]string, family.video)
				}
				if hfsyVideoModels[id].maxTotal == 0 {
					req.Audios = make([]string, family.audio)
				}
				require.NoError(t, req.ValidateUpstreamModel(id))
				req.Duration = family.max
				require.NoError(t, req.ValidateUpstreamModel(id))
				req.Duration = family.min - 1
				require.ErrorContains(t, req.ValidateUpstreamModel(id), "duration")
				req.Duration = family.max + 1
				require.ErrorContains(t, req.ValidateUpstreamModel(id), "duration")
				req.Duration = family.min
				for _, target := range []struct {
					name string
					urls *[]string
					max  int
				}{{"images", &req.Images, family.image}, {"videos", &req.Videos, family.video}, {"audios", &req.Audios, family.audio}} {
					original := *target.urls
					*target.urls = make([]string, target.max+1)
					require.ErrorContains(t, req.ValidateUpstreamModel(id), target.name+" supports at most")
					*target.urls = original
				}
			})
		}
	}
}

func TestHFsyVideoEditAndExtendPreserveSourceFields(t *testing.T) {
	for _, model := range []string{"sd-2.5-4k", "sd-2.5-flash-720-fixed"} {
		for _, mode := range []string{"edit", "extend"} {
			raw := []byte(`{"model":"video-alias","mode":"` + mode + `","prompt":"continue downstream","duration":4,"video_url":"https://cdn.example/source-4s.mp4","images":["https://cdn.example/ref.png"]}`)
			req, err := ParseHFsyVideoRequest(raw)
			require.NoError(t, err)
			require.NoError(t, req.ValidateUpstreamModel(model))
			body, err := req.upstreamBody(model)
			require.NoError(t, err)
			require.JSONEq(t, `{"model":"`+model+`","mode":"`+mode+`","prompt":"continue downstream","duration":4,"video_url":"https://cdn.example/source-4s.mp4","images":["https://cdn.example/ref.png"]}`, string(body))
		}
	}
	// Source URLs are checked before an alias has been resolved.
	_, invalidURL := ParseHFsyVideoRequest([]byte(`{"model":"alias","prompt":"continue","duration":4,"mode":"extend","video_url":"https://media.internal/source.mp4"}`))
	require.ErrorContains(t, invalidURL, "public HTTP(S)")
	for _, test := range []struct{ fields, wantError string }{
		{`"mode":"edit"`, "video_url"},
		{`"video_url":"https://cdn.example/source.mp4"`, "mode"},
		{`"mode":"extend","video_url":"https://cdn.example/source.mp4","videos":["https://cdn.example/ref.mp4"]`, "cannot be combined"},
		{`"mode":"edit","video_url":"https://cdn.example/source.mp4","start_image_url":"https://cdn.example/ref.png"`, "cannot be combined"},
	} {
		req, err := ParseHFsyVideoRequest([]byte(`{"model":"sd-2.5-4k","prompt":"continue","duration":4,` + test.fields + `}`))
		require.NoError(t, err)
		require.ErrorContains(t, req.ValidateUpstreamModel(req.Model), test.wantError)
	}
	req, err := ParseHFsyVideoRequest([]byte(`{"model":"alias","prompt":"continue","orientation":"landscape","duration":5,"mode":"edit","video_url":"https://cdn.example/source.mp4"}`))
	require.NoError(t, err)
	for _, model := range []string{"sd-2-vip-1080", "sd-2-vip-4k"} {
		require.ErrorContains(t, req.ValidateUpstreamModel(model), "unsupported for this model")
	}
}

func TestHFsyVideo4KAndFixedTariffsSurviveTaskSnapshot(t *testing.T) {
	ctx := context.Background()
	svc := &OpenAIGatewayService{
		cache: &bailianBillingStateCache{payload: map[string][]byte{}, claims: map[string]bool{}},
	}
	group := &Group{ID: 25, Platform: PlatformHFsyAPI, RateMultiplier: 1, VideoModelPrices: NormalizeVideoModelPrices(map[string]map[string]float64{
		"sd-2.5-4k":              {"2160p": 3.20},
		"sd-2.5-flash-720-fixed": {"720p": 4.50},
	})}
	key := &APIKey{ID: 26, UserID: 27, User: &User{ID: 27}, GroupID: &group.ID, Group: group}
	account := &Account{ID: 28, Platform: PlatformHFsyAPI, Type: AccountTypeAPIKey}
	for _, test := range []struct {
		model, resolution string
		perRequest        bool
		price             float64
	}{
		{"sd-2.5-4k", "4k", false, 3.20},
		{"sd-2.5-flash-720-fixed", "720p", true, 4.50},
	} {
		t.Run(test.model, func(t *testing.T) {
			for _, duration := range []int{4, 30} {
				req := &HFsyVideoRequest{Model: test.model, Prompt: "river", Orientation: "portrait", Ratio: "3:4", Duration: duration}
				price, estimate, err := svc.SnapshotHFsyVideoPricing(ctx, key, account, req.Model, req)
				require.NoError(t, err)
				require.Equal(t, test.perRequest, price.PerRequest)
				want := test.price
				if !test.perRequest {
					want *= float64(duration)
				}
				require.InDelta(t, want, estimate, 1e-9)

				task := GrokVideoPendingBilling{Platform: PlatformHFsyAPI, UpstreamModel: test.model,
					VideoResolution: test.resolution, VideoDurationSeconds: duration, HFsyPricing: price}
				require.NoError(t, svc.StoreGrokVideoPendingBilling(ctx, "test-task", key.UserID, key.ID, task))
				pending, err := svc.LoadGrokVideoPendingBilling(ctx, "test-task", key.UserID, key.ID)
				require.NoError(t, err)
				require.NotNil(t, pending)
				usage, err := pending.HFsyCompletedUsage()
				require.NoError(t, err)
				require.Equal(t, test.resolution, usage.Resolution)
				cost, err := calculateHFsyVideoCost(pending.HFsyPricing, usage)
				require.NoError(t, err)
				require.InDelta(t, want, cost.ActualCost, 1e-9)
			}
		})
	}
}

func TestHFsyPreviouslyAcceptedFourSecondTasksCanSettle(t *testing.T) {
	for _, tc := range []struct{ model, resolution string }{
		{"sd-2-fast-480", "480p"}, {"sd-2-fast-720", "720p"}, {"sd-2-vip-480", "480p"},
	} {
		pending := GrokVideoPendingBilling{Platform: PlatformHFsyAPI, UpstreamModel: tc.model,
			VideoDurationSeconds: 4, VideoResolution: tc.resolution, HFsyPricing: &VideoTaskPricingSnapshot{}}
		usage, err := pending.HFsyCompletedUsage()
		require.NoError(t, err)
		require.Equal(t, "4", usage.Duration.String())
	}
}

func TestHFsyVideoWorkerRetriesFrozenTariff(t *testing.T) {
	ctx := context.Background()
	group := &Group{ID: 25, Platform: PlatformHFsyAPI, RateMultiplier: 2, VideoModelPrices: map[string]map[string]float64{
		"minimax-h3": {"720p": .125},
	}}
	key := &APIKey{ID: 26, UserID: 27, User: &User{ID: 27}, GroupID: &group.ID, Group: group, Quota: 100}
	account := &Account{ID: 28, Platform: PlatformHFsyAPI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "hfsy-fixture"}}
	logs := &openAIRecordUsageLogRepoStub{inserted: true}
	store := &bailianWorkerStore{t: t, openAIRecordUsageBillingRepoStub: openAIRecordUsageBillingRepoStub{err: errors.New("temporary billing outage")}}
	lanes := NewUsageBillingLaneCombiner(store)
	t.Cleanup(lanes.Stop)
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ProvideUsageBillingRepository(lanes), &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.userRepo = bailianWorkerUserRepo{}
	svc.accountRepo = &openAIRecordUsageAccountRepoStub{account: account}
	svc.cache = &bailianBillingStateCache{payload: map[string][]byte{}, claims: map[string]bool{}}
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(
		`{"success":true,"data":{"id":"h3-task","status":"completed","result_url":"https://cdn.example/h3.mp4"}}`,
	)}
	svc.httpUpstream = upstream
	input := &HFsyVideoRequest{Model: "minimax-h3", Prompt: "@image1 rabbit", Orientation: "portrait", Duration: 5, Images: []string{"https://cdn.example/a.png"}}
	price, estimate, err := svc.SnapshotHFsyVideoPricing(ctx, key, account, input.Model, input)
	require.NoError(t, err)
	require.Equal(t, .25, estimate, "H3 estimate is per request")
	task := &BailianVideoTask{
		TaskID: "hfsyapi:h3-task", UserID: key.UserID, APIKeyID: key.ID, GroupID: group.ID, AccountID: account.ID,
		QuotaPlatform: PlatformHFsyAPI, LeaseToken: "lease-1",
		Pending: GrokVideoPendingBilling{Platform: PlatformHFsyAPI, Model: input.Model, UpstreamModel: input.Model,
			VideoResolution: "720p", VideoDurationSeconds: 5, CreatedAt: GrokVideoPendingCreatedAtNow(), HFsyPricing: price},
	}
	persisted, err := svc.StoreBailianVideoTask(ctx, task)
	require.NoError(t, err)
	require.True(t, persisted)
	keys := NewAPIKeyService(bailianWorkerKeyRepo{}, nil, nil, nil, nil, nil, svc.cfg)
	svc.settleBailianVideoTask(ctx, keys, task)
	require.Equal(t, "pending", store.state)
	require.Equal(t, "5", store.task.Usage.Duration.String())
	require.Zero(t, logs.calls)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "/v1/video/query/h3-task", upstream.request.URL.Path)
	fingerprint := store.lastCmd.RequestFingerprint
	group.VideoModelPrices[input.Model]["720p"], group.RateMultiplier = 25, 25
	store.err = nil
	svc.settleBailianVideoTask(ctx, keys, store.task)
	require.Equal(t, "done", store.state)
	require.Len(t, upstream.requests, 1, "persisted completion does not need another provider lookup")
	require.Equal(t, fingerprint, store.lastCmd.RequestFingerprint)
	require.Equal(t, .25, store.lastCmd.BalanceCost)
	require.Equal(t, .25, logs.lastLog.ActualCost)
}
