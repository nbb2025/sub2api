package service

// Use the per-ID request table and mode tabs at /docs/api?model=<id>.
// The pricing page is authoritative for the *unit*, not the group's retail price.
// These are explicit opt-ins: upstream sync must not publish every sd-* variant.
const (
	hfsySeedance2  = "seedance2"
	hfsySeedance25 = "seedance25"
	hfsySeedance26 = "seedance26"
	hfsyWan        = "wan"
	hfsyHappyWan   = "happywan"
	hfsyKling      = "kling"
	hfsyMuse       = "muse"
	hfsyH3         = "h3"
)

type hfsyVideoModelSpec struct {
	family, resolution, museOperation                         string
	minSeconds, maxSeconds                                    int
	maxPrompt                                                 int
	maxImages, maxVideos, maxAudios, maxTotal                 int
	maxImageBytes                                             int64
	frames, requireTags                                       bool
	requireImage, videoNeedsImage, audioNeedsImage, watermark bool
	perRequest                                                bool
}

func (s hfsyVideoModelSpec) at(resolution string) hfsyVideoModelSpec {
	s.resolution = resolution
	return s
}

func (s hfsyVideoModelSpec) fixed() hfsyVideoModelSpec {
	s.perRequest = true
	return s
}

func (s hfsyVideoModelSpec) flash() hfsyVideoModelSpec {
	s.maxImages, s.maxVideos, s.maxAudios = 10, 5, 5
	return s
}

func (s hfsyVideoModelSpec) noVideo() hfsyVideoModelSpec {
	s.maxVideos = 0
	return s
}

func (s hfsyVideoModelSpec) vip(needsImage bool) hfsyVideoModelSpec {
	s.requireTags, s.videoNeedsImage = true, needsImage
	return s
}

func (s hfsyVideoModelSpec) museSource(operation string, maxSeconds int) hfsyVideoModelSpec {
	s.frames, s.museOperation, s.maxSeconds = false, operation, maxSeconds
	return s
}

var (
	hfsySD2     = hfsyVideoModelSpec{family: hfsySeedance2, minSeconds: 4, maxSeconds: 15, maxPrompt: 10000, maxImages: 9, maxVideos: 3, maxAudios: 3, maxTotal: 12, videoNeedsImage: true}
	hfsySD25    = hfsyVideoModelSpec{family: hfsySeedance25, minSeconds: 4, maxSeconds: 30, maxPrompt: 15000, maxImages: 30, maxVideos: 10, maxAudios: 10, frames: true, requireTags: true}
	hfsySD26    = hfsyVideoModelSpec{family: hfsySeedance26, minSeconds: 4, maxSeconds: 30, maxPrompt: 15000, maxImages: 30, maxVideos: 10, maxAudios: 10, requireTags: true}
	hfsyWan3    = hfsyVideoModelSpec{family: hfsyWan, watermark: true, minSeconds: 2, maxSeconds: 30, maxPrompt: 5000, maxImages: 10, maxVideos: 5, maxAudios: 5}
	hfsyHappy   = hfsyVideoModelSpec{family: hfsyHappyWan, minSeconds: 4, maxSeconds: 45, maxPrompt: 15000, maxImages: 50, maxVideos: 10, maxAudios: 10, maxTotal: 50, maxImageBytes: 20_000_000, frames: true}
	hfsyKling45 = hfsyVideoModelSpec{family: hfsyKling, minSeconds: 4, maxSeconds: 45, maxPrompt: 10000, frames: true}
	hfsyMuse2   = hfsyVideoModelSpec{family: hfsyMuse, resolution: "720p", minSeconds: 4, maxSeconds: 60, maxPrompt: 20000, maxImages: 20, maxVideos: 5, maxAudios: 5, frames: true}
)

var hfsyVideoModels = map[string]hfsyVideoModelSpec{
	"wan-3.0-480":            hfsyWan3.at("480p"),
	"wan-3.0-720":            hfsyWan3.at("720p"),
	"happywan-480":           hfsyHappy.at("480p"),
	"happywan-720":           hfsyHappy.at("720p"),
	"happywan-1080":          hfsyHappy.at("1080p"),
	"happywan-480-nv":        hfsyHappy.noVideo().at("480p"),
	"happywan-720-nv":        hfsyHappy.noVideo().at("720p"),
	"happywan-1080-nv":       hfsyHappy.noVideo().at("1080p"),
	"happywan-480-fixed-nv":  hfsyHappy.noVideo().at("480p").fixed(),
	"happywan-720-fixed-nv":  hfsyHappy.noVideo().at("720p").fixed(),
	"happywan-1080-fixed-nv": hfsyHappy.noVideo().at("1080p").fixed(),
	"muse-video-2.0":         hfsyMuse2,
	"muse-video-2.0-edit":    hfsyMuse2.museSource("edit", 30),
	"muse-video-2.0-extend":  hfsyMuse2.museSource("extend", 60),
	"kling-4.5-480":          hfsyKling45.at("480p"),
	"kling-4.5-1080":         hfsyKling45.at("1080p"),
	"sd-2.6-flash-480":       hfsySD26.flash().at("480p"),
	"sd-2.6-flash-720":       hfsySD26.flash().at("720p"),
	"sd-2.6-flash-720-fixed": hfsySD26.flash().at("720p").fixed(),
	"sd-2.6-flash-1080":      hfsySD26.flash().at("1080p"),
	"sd-2.6-720":             hfsySD26.at("720p"),
	"sd-2.6-1080":            hfsySD26.at("1080p"),
	"sd-2.6-4k":              hfsySD26.at(VideoBillingResolution4K),

	"sd-2.5-480":             hfsySD25.at("480p"),
	"sd-2.5-720":             hfsySD25.at("720p"),
	"sd-2.5-1080":            hfsySD25.at("1080p"),
	"sd-2.5-4k":              hfsySD25.at(VideoBillingResolution4K),
	"sd-2.5-flash-480":       hfsySD25.flash().at("480p"),
	"sd-2.5-flash-720":       hfsySD25.flash().at("720p"),
	"sd-2.5-flash-720-fixed": hfsySD25.flash().at("720p").fixed(),
	"sd-2-fast-480":          hfsySD2.at("480p"),
	"sd-2-fast-720":          hfsySD2.at("720p"),
	"sd-2-mini-480":          hfsySD2.at("480p"),
	"sd-2-mini-720":          hfsySD2.at("720p"),
	"sd-2-vip":               {family: hfsySeedance2, resolution: "480p", minSeconds: 5, maxSeconds: 15, maxPrompt: 15000, maxImages: 9, maxVideos: 3, maxAudios: 3, maxTotal: 12, audioNeedsImage: true, videoNeedsImage: true, watermark: true},
	"sd-2-vip-480":           hfsySD2.vip(true).at("480p"),
	"sd-2-vip-720":           hfsySD2.vip(true).at("720p"),
	"sd-2-vip-1080":          hfsySD2.vip(false).at("1080p"),
	"sd-2-vip-4k":            hfsySD2.vip(false).at(VideoBillingResolution4K),
	"minimax-h3":             {family: hfsyH3, resolution: "720p", minSeconds: 5, maxSeconds: 15, maxPrompt: 7000, maxImages: 9, maxAudios: 3, maxImageBytes: 20_000_000, requireImage: true, perRequest: true, watermark: true},
}
