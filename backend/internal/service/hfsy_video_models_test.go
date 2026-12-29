//go:build unit

package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHFsyNewVideoModelBoundariesAndBilling(t *testing.T) {
	// Keep expected values independent of the gateway's model table.
	for _, tc := range []struct {
		id, tier         string
		min, max, prompt int
		fixed            bool
	}{
		{"wan-3.0-480", "480p", 2, 30, 5000, false},
		{"wan-3.0-720", "720p", 2, 30, 5000, false},
		{"happywan-480", "480p", 4, 45, 15000, false},
		{"happywan-720", "720p", 4, 45, 15000, false},
		{"happywan-1080", "1080p", 4, 45, 15000, false},
		{"happywan-480-nv", "480p", 4, 45, 15000, false},
		{"happywan-720-nv", "720p", 4, 45, 15000, false},
		{"happywan-1080-nv", "1080p", 4, 45, 15000, false},
		{"happywan-480-fixed-nv", "480p", 4, 45, 15000, true},
		{"happywan-720-fixed-nv", "720p", 4, 45, 15000, true},
		{"happywan-1080-fixed-nv", "1080p", 4, 45, 15000, true},
		{"muse-video-2.0", "720p", 4, 60, 20000, false},
		{"muse-video-2.0-edit", "720p", 4, 30, 20000, false},
		{"muse-video-2.0-extend", "720p", 4, 60, 20000, false},
		{"kling-4.5-480", "480p", 4, 45, 10000, false},
		{"kling-4.5-1080", "1080p", 4, 45, 10000, false},
		{"sd-2.6-720", "720p", 4, 30, 15000, false},
		{"sd-2.6-1080", "1080p", 4, 30, 15000, false},
		{"sd-2.6-4k", "4k", 4, 30, 15000, false},
		{"sd-2.6-flash-480", "480p", 4, 30, 15000, false},
		{"sd-2.6-flash-720", "720p", 4, 30, 15000, false},
		{"sd-2.6-flash-720-fixed", "720p", 4, 30, 15000, true},
		{"sd-2.6-flash-1080", "1080p", 4, 30, 15000, false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			svc := &OpenAIGatewayService{}
			group := &Group{ID: 17, Platform: PlatformHFsyAPI, RateMultiplier: 1, VideoModelPrices: NormalizeVideoModelPrices(map[string]map[string]float64{tc.id: {tc.tier: .125}})}
			key := &APIKey{ID: 12, UserID: 33, User: &User{ID: 33}, GroupID: &group.ID, Group: group}
			account := &Account{ID: 15, Platform: PlatformHFsyAPI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public": tc.id}}}
			req := &HFsyVideoRequest{Model: "public", Prompt: strings.Repeat("雪", tc.prompt), Ratio: "21:9"}
			switch {
			case strings.HasPrefix(tc.id, "kling-"):
				req.FunctionMode, req.Resolution = "prompt", tc.tier
			case strings.HasPrefix(tc.id, "muse-"):
				req.Resolution = tc.tier
				if tc.id != "muse-video-2.0" {
					req.Videos = []string{"https://cdn.example/clip.mp4"}
				}
			case !strings.HasPrefix(tc.id, "happywan-"):
				req.Orientation = "landscape"
			}
			for _, secs := range []int{tc.min, tc.max} {
				req.Duration = secs
				price, estimate, err := svc.SnapshotHFsyVideoPricing(context.Background(), key, account, req.Model, req)
				require.NoError(t, err)
				require.Equal(t, tc.fixed, price.PerRequest)
				require.Equal(t, tc.id, price.BillingModels[tc.tier])
				expected := .125
				if !tc.fixed {
					expected *= float64(secs)
				}
				require.InDelta(t, expected, estimate, 1e-9)
				pending := GrokVideoPendingBilling{Platform: PlatformHFsyAPI, UpstreamModel: tc.id, VideoResolution: tc.tier, VideoDurationSeconds: secs, HFsyPricing: price}
				usage, err := pending.HFsyCompletedUsage()
				require.NoError(t, err)
				cost, err := calculateHFsyVideoCost(price, usage)
				require.NoError(t, err)
				require.InDelta(t, expected, cost.ActualCost, 1e-9)
				price.PerRequest = !tc.fixed
				_, err = pending.HFsyCompletedUsage()
				require.Error(t, err)
			}
			for _, secs := range []int{tc.min - 1, tc.max + 1} {
				req.Duration = secs
				require.ErrorContains(t, req.ValidateUpstreamModel(tc.id), "duration")
			}
			req.Duration = tc.min
			group.VideoModelPrices = nil
			_, _, err := svc.SnapshotHFsyVideoPricing(context.Background(), key, account, req.Model, req)
			require.ErrorContains(t, err, "model-specific")
			req.Prompt += "山"
			require.ErrorContains(t, req.ValidateUpstreamModel(tc.id), "prompt")
		})
	}
}

func TestHFsyNativeVideoModes(t *testing.T) {
	for _, tc := range []struct {
		id, fields string
		valid      bool
	}{
		{"sd-2-vip", `"orientation":"portrait","audios":["https://cdn.example/a.mp3"]`, false},
		{"sd-2-vip", `"orientation":"portrait","audios":["https://cdn.example/a.mp3"],"images":["https://cdn.example/a.png"]`, true},
		{"kling-4.5-480", `"resolution":"480p","function_mode":"prompt","ratio":"16:9"`, true},
		{"kling-4.5-1080", `"start_image_url":"https://cdn.example/a.jpg","end_image_url":"https://cdn.example/b.jpg"`, true},
		{"kling-4.5-1080", `"function_mode":"prompt","resolution":"480p"`, false},
		{"kling-4.5-1080", `"start_image_url":"https://cdn.example/a.jpg"`, false},
		{"kling-4.5-480", `"start_image_url":"https://cdn.example/a.jpg","end_image_url":"https://cdn.example/b.jpg","resolution":"480p"`, false},
		{"kling-4.5-480", `"resolution":"480p","function_mode":"prompt","images":[]`, false},
		{"muse-video-2.0", `"resolution":"720p","ratio":"21:9","start_image_url":"https://cdn.example/start.png"`, true},
		{"muse-video-2.0", `"resolution":"720p","ratio":"16:9","orientation":"landscape"`, false},
		{"muse-video-2.0", `"ratio":"16:9"`, false},
		{"muse-video-2.0-edit", `"resolution":"720p","ratio":"9:16","videos":["https://cdn.example/s.mp4"]`, true},
		{"muse-video-2.0-edit", `"resolution":"720p","ratio":"9:16","video_url":"https://cdn.example/s.mp4"`, false},
		{"muse-video-2.0-extend", `"resolution":"720p","ratio":"9:16","videos":[]`, false},
		{"wan-3.0-480", `"orientation":"portrait","videos":["https://cdn.example/v.mov"],"watermark":false,"size":"large"`, true},
		{"wan-3.0-720", `"ratio":"16:9"`, false},
		{"wan-3.0-720", `"orientation":"portrait","video_urls":["https://cdn.example/v.mov"]`, false},
		{"happywan-720", `"ratio":"1:1","videos":["https://cdn.example/a.mp4"]`, true},
		{"happywan-1080-fixed-nv", `"videos":["https://cdn.example/a.mp4"]`, false},
		{"happywan-1080-nv", `"videos":[]`, false},
		{"happywan-480-nv", `"start_image_url":"https://cdn.example/a.png"`, true},
		{"happywan-480", `"start_image_url":"https://cdn.example/a.png","ratio":"16:9"`, false},
		{"sd-2.6-720", `"mode":"edit","video_url":"https://cdn.example/s.mp4","audios":["https://cdn.example/m.wav"]`, true},
		{"sd-2.6-4k", `"mode":"extend","video_url":"https://cdn.example/s.mp4"`, false},
		{"sd-2.6-4k", `"mode":"edit","video_url":"https://cdn.example/s.mp4","videos":[]`, false},
		{"sd-2.6-flash-720", `"mode":"edit","video_url":"http://127.0.0.1/a"`, false},
		{"sd-2.6-flash-480", `"orientation":"landscape","images":["https://cdn.example/a.png"]`, false},
		{"sd-2.6-1080", `"start_image_url":"https://cdn.example/a.png"`, false},
		{"sd-2.6-720-nv", `"orientation":"portrait"`, false},
		{"sd-2.6-4k", `"orientation":"landscape","n":2`, false},
	} {
		raw := `{"model":"public","prompt":"clouds","duration":5,` + tc.fields + "}"
		req, err := ParseHFsyVideoRequest([]byte(raw))
		if err == nil {
			err = req.ValidateUpstreamModel(tc.id)
		}
		if !tc.valid {
			require.Error(t, err, "%s %s", tc.id, tc.fields)
			continue
		}
		require.NoError(t, err, "%s %s", tc.id, tc.fields)
		mapped, err := req.upstreamBody(tc.id)
		require.NoError(t, err)
		require.JSONEq(t, strings.Replace(raw, "public", tc.id, 1), string(mapped))
	}
}

func TestHFsyVideoAssetCounts(t *testing.T) {
	links := func(n int) []string {
		v := make([]string, n)
		for i := range v {
			v[i] = "https://cdn.example/media"
		}
		return v
	}
	for _, tc := range []struct {
		id            string
		img, vid, aud int
		valid         bool
	}{
		{"happywan-720", 50, 0, 0, true}, {"happywan-720", 50, 0, 1, false},
		{"happywan-720", 30, 10, 10, true}, {"happywan-480", 20, 11, 0, false},
		{"sd-2.6-4k", 30, 10, 10, true}, {"sd-2.6-720", 31, 0, 0, false},
		{"sd-2.6-flash-720", 10, 5, 5, true}, {"sd-2.6-flash-480", 10, 6, 0, false},
		{"wan-3.0-480", 10, 5, 5, true}, {"wan-3.0-720", 11, 0, 0, false},
	} {
		raw, err := json.Marshal(HFsyVideoRequest{Model: tc.id, Prompt: "@image1", Duration: 10, Orientation: "landscape", Images: links(tc.img), Videos: links(tc.vid), Audios: links(tc.aud)})
		require.NoError(t, err)
		req, err := ParseHFsyVideoRequest(raw)
		if err == nil {
			err = req.ValidateUpstreamModel(tc.id)
		}
		if tc.valid {
			require.NoError(t, err, tc.id)
		} else {
			require.Error(t, err, tc.id)
		}
	}
}
