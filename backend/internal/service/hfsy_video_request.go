package service

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	HFsyVideoCreatePath = "/v1/video/create"
	HFsyVideoQueryPath  = "/v1/video/query"

	HFsyVideoEndpointCreate GrokMediaEndpoint = "hfsy_video_create"
	HFsyVideoEndpointStatus GrokMediaEndpoint = "hfsy_video_status"

	OpenAIEndpointCapabilityHFsyVideo OpenAIEndpointCapability = "hfsy_video"
)

var hfsyReferenceTag = regexp.MustCompile(`(?i)@(image|video|audio|图片|视频|音频)?([0-9]+)\b`)

// Restrict discovery only. An older integration may still send a mapped ID,
// and polling and pricing must continue to recognize it.
func hfsyHiddenVideoModels(account *Account) map[string]bool {
	if account.Platform != PlatformHFsyAPI {
		return nil
	}
	hidden := make(map[string]bool)
	switch values := account.Extra["video_lt_hidden_models"].(type) {
	case []any:
		for _, raw := range values {
			if id, ok := raw.(string); ok {
				hidden[strings.TrimSpace(id)] = true
			}
		}
	case []string:
		for _, id := range values {
			hidden[strings.TrimSpace(id)] = true
		}
	}
	return hidden
}

// HFsyVideoModelIDs is the default public catalog for accounts without an
// explicit mapping. The validator and admin pricing table keep archived IDs.
func HFsyVideoModelIDs() []string {
	ids := make([]string, 0, len(hfsyVideoModels))
	for id := range hfsyVideoModels {
		switch id {
		case "sd-2-vip", "sd-2-fast-480", "sd-2-fast-720", "sd-2-vip-480",
			"sd-2-vip-720", "sd-2-vip-1080", "sd-2-vip-4k", "sd-2.5-4k":
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (e GrokMediaEndpoint) IsHFsyVideo() bool {
	return e == HFsyVideoEndpointCreate || e == HFsyVideoEndpointStatus
}

// HFsyVideoRequest reads fields needed for routing, validation and settlement.
// Supplier-specific options stay in the original JSON for forwarding.
type HFsyVideoRequest struct {
	Model         string   `json:"model"`
	Prompt        string   `json:"prompt"`
	Duration      int      `json:"duration"`
	Orientation   string   `json:"orientation,omitempty"`
	Ratio         string   `json:"ratio,omitempty"`
	StartImageURL string   `json:"start_image_url,omitempty"`
	EndImageURL   string   `json:"end_image_url,omitempty"`
	Images        []string `json:"images,omitempty"`
	Videos        []string `json:"videos,omitempty"`
	Audios        []string `json:"audios,omitempty"`
	Resolution    string   `json:"resolution,omitempty"`
	FunctionMode  string   `json:"function_mode,omitempty"`
	Mode          string   `json:"mode,omitempty"`
	VideoURL      string   `json:"video_url,omitempty"`
	raw           []byte
	fields        map[string]bool
	options       []string
}

func ParseHFsyVideoRequest(body []byte) (*HFsyVideoRequest, error) {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return nil, fmt.Errorf("HFsyAPI video requires a JSON object")
	}
	var fieldErr error
	var req HFsyVideoRequest
	seen := make(map[string]bool, 12)
	gjson.ParseBytes(body).ForEach(func(key, value gjson.Result) bool {
		name := strings.ToLower(key.String())
		switch name {
		case "api_key", "apikey", "authorization", "access_token", "token":
			fieldErr = fmt.Errorf("use Authorization for video-lt credentials")
			return false
		case "model", "prompt", "duration", "orientation", "ratio", "images", "videos", "audios", "start_image_url", "end_image_url", "resolution", "function_mode", "mode", "video_url":
			if key.String() != name || value.Type == gjson.Null {
				fieldErr = fmt.Errorf("invalid HFsyAPI video field %s", name)
				return false
			}
		default:
			req.options = append(req.options, key.String())
		}
		if seen[name] {
			fieldErr = fmt.Errorf("duplicate HFsyAPI video field %s", name)
			return false
		}
		seen[name] = true
		return true
	})
	if fieldErr != nil {
		return nil, fieldErr
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("invalid HFsyAPI video field type")
	}
	req.Model = strings.TrimSpace(req.Model)
	if gjson.GetBytes(body, "model").Type != gjson.String || req.Model == "" || strings.TrimSpace(req.Prompt) == "" || req.Duration <= 0 {
		return nil, fmt.Errorf("model, prompt and duration are required")
	}
	if len(req.Images)+len(req.Videos)+len(req.Audios) > 50 || len(req.Videos) > 10 || len(req.Audios) > 10 {
		return nil, fmt.Errorf("HFsyAPI reference media count exceeds 50 assets, 10 videos or 10 audios")
	}
	// Validate even public aliases before handing URLs to content moderation.
	if err := req.validateMediaURLs(); err != nil {
		return nil, err
	}
	req.raw, req.fields = body, seen
	return &req, nil
}

func (r *HFsyVideoRequest) upstreamBody(model string) ([]byte, error) {
	if len(r.raw) == 0 {
		wire := *r
		wire.Model = model
		return json.Marshal(wire)
	}
	if gjson.GetBytes(r.raw, "model").String() == model {
		return r.raw, nil
	}
	return sjson.SetBytes(r.raw, "model", model)
}

func (r *HFsyVideoRequest) MediaRequestInfo() GrokMediaRequestInfo {
	info := GrokMediaRequestInfo{Model: r.Model, Prompt: r.Prompt, DurationSeconds: r.Duration, N: 1}
	info.InputImageURLs = append(info.InputImageURLs, r.Images...)
	for _, frameURL := range []string{r.StartImageURL, r.EndImageURL} {
		if frameURL != "" {
			info.InputImageURLs = append(info.InputImageURLs, frameURL)
		}
	}
	return info
}

func (r *HFsyVideoRequest) upstreamSpec(model string) (hfsyVideoModelSpec, error) {
	spec, ok := hfsyVideoModels[model]
	if !ok {
		return spec, fmt.Errorf("unsupported HFsyAPI video model %s", model)
	}
	return spec, r.validate(spec)
}

func (r *HFsyVideoRequest) ValidateUpstreamModel(model string) error {
	_, err := r.upstreamSpec(model)
	return err
}

func (r *HFsyVideoRequest) validateMediaURLs() error {
	for _, media := range []struct {
		field string
		urls  []string
	}{{"images", r.Images}, {"videos", r.Videos}, {"audios", r.Audios}} {
		for _, raw := range media.urls {
			if !validHFsyMediaURL(raw) {
				return fmt.Errorf("%s requires public HTTP(S) URLs", media.field)
			}
		}
	}
	if r.VideoURL != "" && !validHFsyMediaURL(r.VideoURL) {
		return fmt.Errorf("source mode requires a public HTTP(S) video_url")
	}
	for _, frame := range []string{r.StartImageURL, r.EndImageURL} {
		if frame != "" && !validHFsyMediaURL(frame) {
			return fmt.Errorf("frame images require public HTTP(S) URLs")
		}
	}
	return nil
}

// A mode is selected by the mapped model and its own documented fields.
// Do not translate Muse videos[0] into a Seedance video_url or send Kling text
// parameters with frame inputs. The original JSON is forwarded unchanged.
func (r *HFsyVideoRequest) validateMode(spec hfsyVideoModelSpec, contract VideoLTCapabilities) (bool, error) {
	start := r.StartImageURL != "" || r.fields["start_image_url"]
	end := r.EndImageURL != "" || r.fields["end_image_url"]
	frames := start || end
	orient := r.Orientation != "" || r.fields["orientation"]
	ratio := r.Ratio != "" || r.fields["ratio"]
	res := r.Resolution != "" || r.fields["resolution"]
	function := r.FunctionMode != "" || r.fields["function_mode"]
	source := r.Mode != "" || r.VideoURL != "" || r.fields["mode"] || r.fields["video_url"]
	if source {
		if len(contract.SourceModes) == 0 {
			return false, fmt.Errorf("mode and video_url are unsupported for this model")
		}
		if !slices.Contains(contract.SourceModes, r.Mode) {
			return false, fmt.Errorf("invalid source video mode for this model")
		}
		if !validHFsyMediaURL(r.VideoURL) {
			return false, fmt.Errorf("source mode requires a public HTTP(S) video_url")
		}
		if frames || r.Videos != nil || orient || ratio || res || function {
			return false, fmt.Errorf("source mode cannot be combined with frame images, videos or output format fields")
		}
		return true, nil
	}
	if frames {
		if !spec.frames || r.StartImageURL == "" || (end && r.EndImageURL == "") {
			return false, fmt.Errorf("frame mode requires a supported model and start_image_url")
		}
		if r.Images != nil || r.Videos != nil || r.Audios != nil || orient || function {
			return false, fmt.Errorf("frame mode cannot be combined with reference arrays, orientation or function_mode")
		}
		if spec.family != hfsyMuse {
			if ratio || res {
				return false, fmt.Errorf("frame mode requires omitting ratio and resolution")
			}
			if contract.Frames == "pair" && r.EndImageURL == "" {
				return false, fmt.Errorf("the Kling frame mode requires both start_image_url and end_image_url")
			}
			return false, nil
		}
		if end {
			return false, fmt.Errorf("the Muse model accepts only start_image_url")
		}
	}
	if ratio {
		if spec.family == hfsyH3 {
			return false, fmt.Errorf("use orientation to select the MiniMax H3 aspect ratio")
		}
		if !slices.Contains(contract.Ratios, r.Ratio) {
			return false, fmt.Errorf("unsupported ratio")
		}
	}
	if function && spec.family != hfsyKling {
		return false, fmt.Errorf("function_mode is only supported for Kling text generation")
	}
	switch spec.family {
	case hfsyKling:
		if orient || r.FunctionMode != "prompt" || r.Resolution != spec.resolution {
			return false, fmt.Errorf("text generation with Kling requires function_mode=prompt and resolution=%s without orientation", spec.resolution)
		}
	case hfsyMuse:
		if orient || !ratio || r.Resolution != spec.resolution {
			return false, fmt.Errorf("the Muse model requires ratio and resolution=%s without orientation", spec.resolution)
		}
	default:
		if res {
			return false, fmt.Errorf("resolution is fixed by the model and must be omitted")
		}
		// HappyWan uses ratio, and also shows orientation in its cURL example.
		if (spec.family != hfsyHappyWan || orient) && r.Orientation != "landscape" && r.Orientation != "portrait" {
			return false, fmt.Errorf("orientation must be landscape or portrait")
		}
	}
	return false, nil
}

func (r *HFsyVideoRequest) validate(spec hfsyVideoModelSpec) error {
	// Legacy integrations accept supplier extensions. For newly added models,
	// allow only options present in the per-model tables or cURL examples.
	if spec.family != hfsySeedance2 && spec.family != hfsySeedance25 && spec.family != hfsyH3 {
		for _, key := range r.options {
			if key == "size" && (spec.family == hfsyWan || spec.family == hfsyHappyWan || spec.family == hfsySeedance26) &&
				r.Mode == "" && r.StartImageURL == "" && gjson.GetBytes(r.raw, "size").String() == "large" {
				continue
			}
			if key == "watermark" && spec.family == hfsyWan && gjson.GetBytes(r.raw, "watermark").IsBool() {
				continue
			}
			return fmt.Errorf("unsupported field for this HFsyAPI video model")
		}
	}
	if r.Duration < spec.minSeconds || r.Duration > spec.maxSeconds {
		return fmt.Errorf("duration must be an integer between %d and %d seconds", spec.minSeconds, spec.maxSeconds)
	}
	if utf8.RuneCountInString(r.Prompt) > spec.maxPrompt {
		return fmt.Errorf("prompt exceeds %d characters", spec.maxPrompt)
	}
	contract := spec.capabilities()
	sourceVideoMode, err := r.validateMode(spec, contract)
	if err != nil {
		return err
	}
	if (spec.requireImage || (spec.videoNeedsImage && len(r.Videos) > 0) || (spec.audioNeedsImage && len(r.Audios) > 0)) && len(r.Images) == 0 {
		return fmt.Errorf("at least one reference image is required")
	}
	if spec.museOperation != "" && len(r.Videos) == 0 {
		return fmt.Errorf("the Muse edit and extend modes require the source video in videos[0]")
	}
	for _, medium := range []struct {
		name string
		urls []string
		max  int
	}{{"images", r.Images, spec.maxImages}, {"videos", r.Videos, spec.maxVideos}, {"audios", r.Audios, spec.maxAudios}} {
		if len(medium.urls) > medium.max || (medium.max == 0 && medium.urls != nil) {
			return fmt.Errorf("%s supports at most %d reference URLs for this model", medium.name, medium.max)
		}
	}
	total := len(r.Images) + len(r.Videos) + len(r.Audios)
	if spec.maxTotal > 0 && total > spec.maxTotal {
		return fmt.Errorf("at most %d reference assets are allowed in total", spec.maxTotal)
	}
	// The gateway sees URLs only. Reject combinations that cannot fit even
	// with minimum-length clips. Upstream verifies the actual media.
	for _, medium := range []struct {
		kind  string
		count int
	}{{"video", len(r.Videos)}, {"audio", len(r.Audios)}} {
		limits := contract.Files[medium.kind]
		if limits.TotalSeconds > 0 && medium.count*limits.MinSeconds > limits.TotalSeconds {
			return fmt.Errorf("reference %s clips cannot fit the %d second total", medium.kind, limits.TotalSeconds)
		}
	}
	if contract.VideoWithinOutput && len(r.Videos)*contract.Files["video"].MinSeconds > r.Duration {
		return fmt.Errorf("reference videos for HappyWan must fit the output duration")
	}
	if sourceVideoMode || (total == 0 && !spec.requireTags) {
		return nil
	}
	tags := hfsyReferenceTag.FindAllStringSubmatch(r.Prompt, -1)
	if spec.requireTags && total > 0 && len(tags) == 0 {
		return fmt.Errorf("reference media requires @image1, @video1 or @audio1 tags in the prompt")
	}
	counts := map[string]int{"": total, "image": len(r.Images), "video": len(r.Videos), "audio": len(r.Audios),
		"图片": len(r.Images), "视频": len(r.Videos), "音频": len(r.Audios)}
	for _, tag := range tags {
		index, err := strconv.Atoi(tag[2])
		if err != nil || index < 1 || index > counts[strings.ToLower(tag[1])] {
			return fmt.Errorf("prompt contains a reference tag without matching media")
		}
	}
	return nil
}

func validHFsyMediaURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsGlobalUnicast() && !addr.IsPrivate()
	}
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".localhost") &&
		!strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".internal")
}
