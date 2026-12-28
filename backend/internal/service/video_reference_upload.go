package service

import (
	"context"
	"slices"
	"strings"
)

type VideoReferenceUploadRules struct {
	Platform      string `json:"platform"`
	MaxImageBytes int64  `json:"max_image_bytes"`
	VideoAllowed  bool   `json:"video_allowed"`
	// A public alias can point to multiple accounts. The uploader must
	// enforce the intersection without exposing private upstream model IDs.
	MediaProfiles     []string              `json:"media_profiles,omitempty"`
	VideoCapabilities []VideoLTCapabilities `json:"video_capabilities,omitempty"`
}

// ReferenceUploadRules resolves the media capabilities of the accounts that
// could serve a public model, without taking a slot or making an upstream call.
func (s *OpenAIGatewayService) ReferenceUploadRules(ctx context.Context, groupID *int64, platform, model string) (VideoReferenceUploadRules, error) {
	accounts, err := s.listSchedulableAccounts(ctx, groupID, platform)
	if err != nil {
		return VideoReferenceUploadRules{}, err
	}
	return referenceUploadRules(accounts, platform, model)
}

func referenceUploadRules(accounts []Account, platform, model string) (VideoReferenceUploadRules, error) {
	rules := VideoReferenceUploadRules{Platform: platform, VideoAllowed: true}
	var seen []hfsyVideoModelSpec
	capability := OpenAIEndpointCapabilityBailianVideo
	if platform == PlatformHFsyAPI {
		capability = OpenAIEndpointCapabilityHFsyVideo
	}
	for i := range accounts {
		account := &accounts[i]
		if account.Platform != platform || !account.SupportsOpenAIEndpointCapability(capability) ||
			strings.TrimSpace(account.GetCredential("api_key")) == "" || !account.IsModelSupported(model) {
			continue
		}
		mapped := account.GetMappedModel(model)
		var imageLimit int64
		switch platform {
		case PlatformBailian:
			if !slices.Contains(BailianVideoModelIDs(), mapped) {
				continue
			}
			imageLimit = 20_000_000
		case PlatformHFsyAPI:
			spec, ok := hfsyVideoModels[mapped]
			if !ok {
				continue
			}
			profile := spec.capabilities()
			imageLimit = profile.Files["image"].MaxBytes
			// A group can have many accounts with identical constraints.
			// Return each distinct profile only once, never the target name.
			if !slices.Contains(seen, spec) {
				seen = append(seen, spec)
				rules.VideoCapabilities = append(rules.VideoCapabilities, profile)
			}
			if !slices.Contains(rules.MediaProfiles, spec.family) {
				rules.MediaProfiles = append(rules.MediaProfiles, spec.family)
			}
			rules.VideoAllowed = rules.VideoAllowed && (profile.Files["video"].MaxBytes > 0 || profile.Files["source"].MaxBytes > 0)
		default:
			continue
		}
		if rules.MaxImageBytes == 0 || imageLimit < rules.MaxImageBytes {
			rules.MaxImageBytes = imageLimit
		}
	}
	if rules.MaxImageBytes == 0 {
		return VideoReferenceUploadRules{}, ErrNoAvailableAccounts
	}
	return rules, nil
}
