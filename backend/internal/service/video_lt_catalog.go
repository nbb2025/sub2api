package service

import (
	"context"
	"slices"
	"sort"
	"strings"
)

// VideoLTCapabilities is a versioned data-only declaration. The server owns
// model IDs and limits. Clients own a finite set of request encoders. No
// upstream names, credentials, URL templates or executable rules are sent.
type VideoLTCapabilities struct {
	Version           int                          `json:"version"`
	Protocol          string                       `json:"protocol"`
	Family            string                       `json:"family"`
	Resolution        string                       `json:"resolution"`
	MinDuration       int                          `json:"minDuration"`
	MaxDuration       int                          `json:"maxDuration"`
	PromptLimit       int                          `json:"promptLimit"`
	Counts            map[string]int               `json:"counts"`
	MaxTotal          int                          `json:"maxTotal,omitempty"`
	Ratios            []string                     `json:"ratios"`
	Frames            string                       `json:"frames,omitempty"`
	RequireImage      bool                         `json:"requireImage,omitempty"`
	VideoNeedsImage   bool                         `json:"videoNeedsImage,omitempty"`
	AudioNeedsImage   bool                         `json:"audioNeedsImage,omitempty"`
	RequireTags       bool                         `json:"requireTags,omitempty"`
	PerRequest        bool                         `json:"perRequest"`
	OrientationOnly   bool                         `json:"orientationOnly,omitempty"`
	SupportsWatermark bool                         `json:"supportsWatermark,omitempty"`
	SourceModes       []string                     `json:"sourceModes,omitempty"`
	MuseOperation     string                       `json:"museOperation,omitempty"`
	VideoWithinOutput bool                         `json:"videoWithinOutput,omitempty"`
	Files             map[string]VideoLTFileLimits `json:"files"`
}

// MaxBytes always bounds our direct uploads. UploadOnlyBytes distinguishes
// a local cap from a documented provider limit. RecommendedBytes is advisory.
// Missing duration limits mean no documented constraint.
type VideoLTFileLimits struct {
	Extensions       []string `json:"extensions"`
	MaxBytes         int64    `json:"maxBytes"`
	TotalBytes       int64    `json:"totalBytes,omitempty"`
	RecommendedBytes int64    `json:"recommendedBytes,omitempty"`
	UploadOnlyBytes  bool     `json:"uploadOnlyBytes,omitempty"`
	MinShortEdge     int      `json:"minShortEdge,omitempty"`
	MaxShortEdge     int      `json:"maxShortEdge,omitempty"`
	MinSeconds       int      `json:"minSeconds,omitempty"`
	MaxSeconds       int      `json:"maxSeconds,omitempty"`
	TotalSeconds     int      `json:"totalSeconds,omitempty"`
}

func (spec hfsyVideoModelSpec) capabilities() VideoLTCapabilities {
	c := VideoLTCapabilities{
		Version: 1, Protocol: PlatformHFsyAPI, Family: spec.family, Resolution: spec.resolution,
		MinDuration: spec.minSeconds, MaxDuration: spec.maxSeconds, PromptLimit: spec.maxPrompt,
		Counts:   map[string]int{"image": spec.maxImages, "video": spec.maxVideos, "audio": spec.maxAudios},
		MaxTotal: spec.maxTotal, Ratios: []string{"16:9", "9:16", "4:3", "3:4", "1:1", "21:9"},
		RequireImage: spec.requireImage, VideoNeedsImage: spec.videoNeedsImage, AudioNeedsImage: spec.audioNeedsImage,
		RequireTags: spec.requireTags, PerRequest: spec.perRequest, SupportsWatermark: spec.watermark,
		MuseOperation: spec.museOperation, Files: make(map[string]VideoLTFileLimits, 3),
	}
	if spec.frames {
		c.Frames = "optionalEnd"
	}
	image := VideoLTFileLimits{Extensions: []string{"jpg", "jpeg", "png", "webp", "gif"}, MaxBytes: 200_000_000, TotalBytes: 200_000_000, RecommendedBytes: 20_000_000}
	if spec.maxImageBytes > 0 {
		image.MaxBytes = spec.maxImageBytes
		image.TotalBytes, image.RecommendedBytes = 0, 0
	}
	video := VideoLTFileLimits{Extensions: []string{"mp4", "mov"}, MaxBytes: 200_000_000}
	audio := VideoLTFileLimits{Extensions: []string{"mp3", "wav"}, MaxBytes: 15_000_000}
	switch spec.family {
	case hfsyH3, hfsySeedance2, hfsyWan:
		video.MinShortEdge, video.MaxShortEdge = 720, 2160
		video.MinSeconds, video.MaxSeconds, video.TotalSeconds = 3, 10, 15
		audio.MinSeconds, audio.MaxSeconds, audio.TotalSeconds = 3, 10, 15
		audio.Extensions = append(audio.Extensions, "m4a", "aac", "ogg", "webm")
		if spec.family == hfsyH3 {
			c.OrientationOnly = true
			c.Ratios = c.Ratios[:2]
		}
	case hfsySeedance25, hfsySeedance26:
		// The original is not a reference clip. The edit and extend
		// tabs do not impose the videos[] duration budget on video_url.
		c.Files["source"] = VideoLTFileLimits{Extensions: []string{"mp4", "mov"}, MaxBytes: 200_000_000, UploadOnlyBytes: true}
		c.SourceModes = []string{"edit"}
		if spec.family == hfsySeedance25 {
			c.SourceModes = append(c.SourceModes, "extend")
		}
		video.MinSeconds, video.MaxSeconds, video.TotalSeconds = 2, 30, 30
		audio.MinSeconds, audio.MaxSeconds, audio.TotalSeconds = 2, 30, 30
	case hfsyHappyWan:
		image.Extensions = []string{"jpg", "jpeg", "png", "webp", "bmp"}
		image.MinShortEdge = 400
		video.MaxBytes = 100_000_000
		video.MinSeconds, video.MaxSeconds, video.TotalSeconds = 1, 30, 45
		audio.MinSeconds, audio.MaxSeconds, audio.TotalSeconds = 3, 45, 45
		c.VideoWithinOutput = spec.maxVideos > 0
	case hfsyMuse:
		video.UploadOnlyBytes, audio.UploadOnlyBytes = true, true
		if spec.frames {
			c.Frames = "first"
		}
		video.MinSeconds, video.MaxSeconds, video.TotalSeconds = 4, 30, 30
	case hfsyKling:
		c.Frames = "pair"
		// Frame URLs have no documented byte cap. The uploader separately
		// limits the pair as a whole, with a recommended size per frame.
		image.UploadOnlyBytes = true
	}
	if spec.maxImages > 0 || spec.frames {
		c.Files["image"] = image
	}
	if spec.maxVideos > 0 {
		c.Files["video"] = video
	}
	if spec.maxAudios > 0 {
		c.Files["audio"] = audio
	}
	return c
}

// Keep all mappings private. If two schedulable targets disagree about a
// public name's operation, billing unit or input limits, never advertise
// either contract for that alias.
func resolveVideoLTSpecs(accounts []Account, ids []string) map[string]hfsyVideoModelSpec {
	specs := make(map[string]hfsyVideoModelSpec, len(ids))
	for _, id := range ids {
		for i := range accounts {
			account := &accounts[i]
			if account.Platform != PlatformHFsyAPI || !account.IsModelSupported(id) {
				continue
			}
			spec, valid := hfsyVideoModels[account.GetMappedModel(id)]
			if prior, seen := specs[id]; !valid || (seen && prior != spec) {
				delete(specs, id)
				break
			}
			specs[id] = spec
		}
	}
	return specs
}

func (s *GatewayService) VideoLTCatalog(ctx context.Context, groupID *int64) ([]string, map[string]VideoLTCapabilities, error) {
	ids, specs, err := s.getAvailableModels(ctx, groupID, PlatformHFsyAPI, s.cfg.UsesSharedSimpleModePool())
	if err != nil {
		return nil, nil, err
	}
	if ids == nil {
		ids = HFsyVideoModelIDs()
		specs = hfsyVideoModels
	}
	profiles := make(map[string]VideoLTCapabilities, len(ids))
	listed := make([]string, 0, len(ids))
	for _, id := range ids {
		if spec, ok := specs[id]; ok {
			profiles[id] = spec.capabilities()
			listed = append(listed, id)
		}
	}
	return listed, profiles, nil
}

// VideoLTAdminCatalog includes compatibility entries so existing tariffs
// remain editable. Public model discovery always goes through VideoLTCatalog.
func VideoLTAdminCatalog() []VideoLTAdminModel {
	ids := make([]string, 0, len(hfsyVideoModels))
	for id := range hfsyVideoModels {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	defaults := HFsyVideoModelIDs()
	items := make([]VideoLTAdminModel, 0, len(ids))
	for _, id := range ids {
		items = append(items, VideoLTAdminModel{ID: id, Legacy: !slices.Contains(defaults, id), Capabilities: hfsyVideoModels[id].capabilities()})
	}
	return items
}

type VideoLTAdminModel struct {
	ID           string              `json:"id"`
	Legacy       bool                `json:"legacy,omitempty"`
	Capabilities VideoLTCapabilities `json:"video_capabilities"`
}

// CompositeVideoLTProfiles resolves a batch with the same ownership and
// explicit-route precedence as native video submission. Never infer a
// protocol from the public ID alone or expose the private mapped model.
func (s *GatewayService) CompositeVideoLTProfiles(ctx context.Context, groupID *int64, ids []string) map[string]VideoLTCapabilities {
	if groupID == nil || *groupID <= 0 || len(ids) == 0 || s.accountRepo == nil {
		return nil
	}
	accounts, err := s.accountRepo.ListModelAvailabilityCandidates(ctx, groupID, compositeOwnershipQueryPlatforms(), false)
	if err != nil {
		return nil
	}
	var routes []CompositeModelRoute
	if r := s.compositeResolver; r != nil && r.repo != nil {
		routes, err = r.repo.ListByGroup(ctx, *groupID, false)
		if err != nil {
			return nil
		}
	}
	out := make(map[string]VideoLTCapabilities)
	for _, id := range ids {
		target := id
		if route, matched := matchCompositeRoute(routes, id, CompositeRouteEndpointAny); matched {
			if route.TargetPlatform != PlatformHFsyAPI {
				continue
			}
			if mapped := strings.TrimSpace(route.UpstreamModel); mapped != "" {
				target = mapped
			}
		} else if owner := compositeModelOwnershipForAccounts(accounts, id); owner.TargetPlatform != PlatformHFsyAPI {
			continue
		}
		if spec, ok := resolveVideoLTSpecs(accounts, []string{target})[target]; ok {
			out[id] = spec.capabilities()
		}
	}
	return out
}
