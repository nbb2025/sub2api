//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBailianHandlerTaskOwnershipAndBillingClaim(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformBailian)
	upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"request_id":"trace","output":{"task_id":"wan-task","task_status":"PENDING"}}`))}, nil
	}
	newContext := func(method string) (*gin.Context, *httptest.ResponseRecorder) {
		c, w := grokMediaSlotContext(context.Background(), method == http.MethodPost)
		key, _ := middleware.GetAPIKeyFromContext(c)
		price := 0.1
		key.Group.Platform, key.Group.VideoPrice1080P = service.PlatformBailian, &price
		key.Group.AllowImageGeneration = false // video has independent platform admission
		body := ""
		if method == http.MethodPost {
			body = `{"model":"wan3.0-video-prime","input":{"prompt":"waves"},"parameters":{"duration":30}}`
		}
		c.Request = httptest.NewRequest(method, service.BailianVideoCreatePath, strings.NewReader(body))
		c.Params = gin.Params{{Key: "task_id", Value: "wan-task"}}
		return c, w
	}
	c, w := newContext(http.MethodPost)
	h.BailianVideo(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Len(t, bindings.pending, 1)
	slots.assertReleased(t)
	c, w = newContext(http.MethodGet)
	h.BailianVideo(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	c, w = newContext(http.MethodGet)
	c.Request.URL.Path = "/v1/videos/wan-task"
	c.Params = gin.Params{{Key: "request_id", Value: "wan-task"}}
	h.BailianVideo(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, EndpointBailianTasks, GetUpstreamEndpoint(c, service.PlatformBailian))
	for _, other := range []string{"user", "key", "group", "task", "provider"} {
		c, w = newContext(http.MethodGet)
		key, _ := middleware.GetAPIKeyFromContext(c)
		switch other {
		case "user":
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11, Concurrency: 5})
		case "key":
			key.ID = 21
		case "group":
			id := int64(25)
			key.GroupID = &id
		case "task":
			c.Params = gin.Params{{Key: "task_id", Value: "other"}}
		case "provider":
			c.Params = gin.Params{{Key: "request_id", Value: "wan-task"}}
		}
		before := upstream.calls
		if other == "provider" {
			h.GrokVideoStatus(c)
		} else {
			h.BailianVideo(c)
		}
		require.Equal(t, 404, w.Code, other+": "+w.Body.String())
		require.Equal(t, before, upstream.calls)
		slots.assertReleased(t)
	}
	c, _ = newContext(http.MethodGet)
	key, _ := middleware.GetAPIKeyFromContext(c)
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	result := &service.OpenAIForwardResult{ResponseID: "bailian:wan-task", VideoCount: 1, VideoUsage: &domain.VideoUsage{Provider: service.PlatformBailian, InputVideoDuration: json.Number("5.125"), OutputVideoDuration: json.Number("6.375"), Duration: json.Number("11.5"), Resolution: "1080p"}}
	for i := range 20 {
		bill, err := prepareDurableVideoCompletionBilling(context.Background(), h, key, subject, result.ResponseID, service.PlatformBailian, result)
		require.NoError(t, err)
		if i == 0 {
			require.NotNil(t, bill)
			require.Equal(t, "11.5", bill.VideoUsage.Duration.String())
			require.Equal(t, "wan3.0-video-prime", bill.BillingModel)
			// A lease alone is not evidence of a committed charge.
			inflight, err := prepareDurableVideoCompletionBilling(context.Background(), h, key, subject, result.ResponseID, service.PlatformBailian, result)
			require.Error(t, err)
			require.Nil(t, inflight)
			require.NoError(t, h.gatewayService.MarkBailianVideoSettled(context.Background(), result.ResponseID, subject.UserID, key.ID))
		} else {
			require.Nil(t, bill)
		}
	}
	require.Len(t, bindings.billed, 1)
}

func TestBailianWorkbenchInlineCreationReachesProviderWithoutSession(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformBailian)
	body := `{"model":"wan3.0-video","input":{"prompt":"test","media":[{"type":"reference_video","url":"data:video/mp4;base64,AAAA"},{"type":"reference_audio","url":"data:audio/wav;base64,AA=="}]},"parameters":{"duration":2,"resolution":"480P"}}`
	upstream.call = func(req *http.Request, id int64) (*http.Response, error) {
		require.True(t, strings.HasSuffix(req.URL.Path, service.BailianVideoCreatePath))
		require.Empty(t, req.Header.Get("X-Iagent-Studio-Session"))
		forwarded, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Contains(t, string(forwarded), "data:video/mp4;base64,AAAA")
		require.Contains(t, string(forwarded), "data:audio/wav;base64,AA==")
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"output":{"task_id":"wan-inline-fixture","task_status":"PENDING"}}`))}, nil
	}
	c, w := grokMediaSlotContext(context.Background(), true)
	key, _ := middleware.GetAPIKeyFromContext(c)
	price := 0.1
	key.Group.Platform, key.Group.VideoPrice480P = service.PlatformBailian, &price
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/wan/workbench/videos/generations", strings.NewReader(body))
	c.Request = c.Request.WithContext(service.WithBailianWorkbenchMedia(c.Request.Context()))
	h.BailianVideo(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, upstream.calls)
	require.Len(t, bindings.pending, 1)
	slots.assertReleased(t)
}

type bailianHandlerBillingRepo struct {
	service.UsageBillingRepository
	err    error
	calls  int
	before func()
}

func (r *bailianHandlerBillingRepo) Apply(context.Context, *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.calls++
	if r.before != nil {
		r.before()
	}
	return &service.UsageBillingApplyResult{Applied: r.err == nil}, r.err
}

type bailianHandlerUsageRepo struct{ service.UsageLogRepository }

func (*bailianHandlerUsageRepo) Create(context.Context, *service.UsageLog) (bool, error) {
	return true, nil
}

type bailianReleasableCache struct{ *grokMediaSlotBindings }

func (c bailianReleasableCache) ReleaseGrokVideoBilled(_ context.Context, key string) error {
	delete(c.billed, key)
	return nil
}

func TestBailianHandlerCommitsSettlementBeforeReleasingResult(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformBailian)
	raw := `{"output":{"task_id":"wan-task","task_status":"PENDING"}}`
	upstream.call = func(*http.Request, int64) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(raw))}, nil
	}
	nativeContext := func(method string) (*gin.Context, *httptest.ResponseRecorder) {
		c, w := grokMediaSlotContext(context.Background(), method == http.MethodPost)
		key, _ := middleware.GetAPIKeyFromContext(c)
		key.Group.Platform = service.PlatformBailian
		body := ""
		if method == http.MethodPost {
			body = `{"model":"wan3.0-video","input":{"prompt":"waves"}}`
		}
		c.Request = httptest.NewRequest(method, service.BailianVideoCreatePath, strings.NewReader(body))
		c.Params = gin.Params{{Key: "task_id", Value: "wan-task"}}
		return c, w
	}
	c, w := nativeContext(http.MethodPost)
	h.BailianVideo(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	// Switch the fixture from simple mode to a real durable-billing boundary.
	// The accepted job's explicit free tariff remains frozen in its snapshot.
	h.cfg.RunMode = "standard"
	billing := &bailianHandlerBillingRepo{err: errors.New("temporary database failure")}
	accounts := []service.Account{{ID: 1, Platform: service.PlatformBailian, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 50, GroupIDs: []int64{24},
		Credentials: map[string]any{"api_key": "supplier-test-key", "base_url": "https://workspace.cn-beijing.maas.aliyuncs.com"}}}
	repo := grokMediaSlotRepo{openAIImagesFailoverAccountRepo: openAIImagesFailoverAccountRepo{accounts: accounts}}
	h.gatewayService = service.NewOpenAIGatewayService(repo, &bailianHandlerUsageRepo{}, billing, nil, nil, nil,
		bailianReleasableCache{bindings}, h.cfg, nil, service.NewConcurrencyService(slots), service.NewBillingService(h.cfg, nil), nil,
		h.billingCacheService, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	raw = `{"output":{"task_id":"wan-task","task_status":"SUCCEEDED","video_url":"https://cdn.example/paid.mp4"},"usage":{"video_count":1,"input_video_duration":0,"output_video_duration":30,"duration":30,"SR":1080}}`
	c, w = nativeContext(http.MethodGet)
	billing.before = func() { require.Empty(t, w.Body.String(), "native video URL must wait for the commit") }
	h.BailianVideo(c)
	require.Equal(t, 503, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "paid.mp4")
	require.Empty(t, bindings.billed, "failed durable billing releases the lease")
	billing.err = nil
	c, w = nativeContext(http.MethodGet)
	h.BailianVideo(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "paid.mp4")
	require.Equal(t, 2, billing.calls)
	c, w = nativeContext(http.MethodGet)
	h.BailianVideo(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, 2, billing.calls, "post-commit marker skips repeat settlement")
	slots.assertReleased(t)
}

type bailianHandlerTaskStore struct {
	bailianHandlerBillingRepo
	task *service.BailianVideoTask
}

func (r *bailianHandlerTaskStore) SaveBailianVideoTask(_ context.Context, task *service.BailianVideoTask) error {
	r.task = task
	return nil
}

func (r *bailianHandlerTaskStore) GetBailianVideoTask(_ context.Context, key string) (*service.BailianVideoTask, error) {
	if r.task != nil && key == r.task.StorageKey() {
		return r.task, nil
	}
	return nil, nil
}

func (*bailianHandlerTaskStore) LeaseBailianVideoTasks(context.Context, int) ([]*service.BailianVideoTask, error) {
	return nil, nil
}

func (*bailianHandlerTaskStore) UpdateBailianVideoTask(context.Context, *service.BailianVideoTask, string, time.Time) error {
	return nil
}

type bailianHandlerFaultyCache struct {
	bailianReleasableCache
	offline bool
}

func (c *bailianHandlerFaultyCache) SetSessionAccountID(ctx context.Context, group int64, key string, id int64, ttl time.Duration) error {
	if c.offline {
		return errors.New("temporary Redis write failure")
	}
	return c.bailianReleasableCache.SetSessionAccountID(ctx, group, key, id, ttl)
}

func (c *bailianHandlerFaultyCache) SetGrokVideoPendingBilling(ctx context.Context, key string, body []byte, ttl time.Duration) error {
	if c.offline {
		return errors.New("temporary Redis write failure")
	}
	return c.bailianReleasableCache.SetGrokVideoPendingBilling(ctx, key, body, ttl)
}

func TestBailianAcceptedIDSurvivesUnavailableRedisWrites(t *testing.T) {
	h, slots, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformBailian)
	cache := &bailianHandlerFaultyCache{bailianReleasableCache: bailianReleasableCache{bindings}, offline: true}
	store := &bailianHandlerTaskStore{}
	accounts := []service.Account{{ID: 1, Platform: service.PlatformBailian, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 50, GroupIDs: []int64{24},
		Credentials: map[string]any{"api_key": "supplier-test-key", "base_url": "https://workspace.cn-beijing.maas.aliyuncs.com"}}}
	repo := grokMediaSlotRepo{openAIImagesFailoverAccountRepo: openAIImagesFailoverAccountRepo{accounts: accounts}}
	h.gatewayService = service.NewOpenAIGatewayService(repo, &bailianHandlerUsageRepo{}, store, nil, nil, nil,
		cache, h.cfg, nil, service.NewConcurrencyService(slots), service.NewBillingService(h.cfg, nil), nil,
		h.billingCacheService, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	creates := 0
	upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
		body := `{"output":{"task_id":"recoverable","task_status":"PENDING"}}`
		if req.Method == http.MethodPost {
			creates++
		} else {
			body = `{"output":{"task_id":"recoverable","task_status":"SUCCEEDED","video_url":"https://cdn.example/paid.mp4"},"usage":{"video_count":1,"input_video_duration":0,"output_video_duration":5,"duration":5,"SR":1080}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		c, w := grokMediaSlotContext(context.Background(), method == http.MethodPost)
		key, _ := middleware.GetAPIKeyFromContext(c)
		key.Group.Platform = service.PlatformBailian
		c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
		c.Params = gin.Params{{Key: "task_id", Value: "recoverable"}}
		h.BailianVideo(c)
		return w
	}
	w := request(http.MethodPost, service.BailianVideoCreatePath, `{"model":"wan3.0-video","input":{"prompt":"waves"}}`)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"task_id":"recoverable"`)
	require.Equal(t, service.BailianTaskKey("recoverable"), store.task.TaskID)
	require.Empty(t, bindings.pending)

	cache.offline = false
	h.cfg.RunMode = "standard"
	for range 2 {
		w = request(http.MethodGet, "/api/v1/tasks/recoverable", "")
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "paid.mp4")
	}
	require.Equal(t, 1, creates)
	require.Equal(t, 1, store.calls)
	slots.assertReleased(t)
}
