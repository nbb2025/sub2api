package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReferenceUploadRulesUseMappedModels(t *testing.T) {
	account := func(platform, mapped string) Account {
		return Account{Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"api_key": "fixture", "base_url": "https://video.example",
			"model_mapping": map[string]any{"public-video": mapped},
		}}
	}
	seedance := account(PlatformHFsyAPI, "sd-2.5-flash-480")
	h3 := account(PlatformHFsyAPI, "minimax-h3")
	wan := account(PlatformBailian, "wan3.0-video-prime")
	for _, tc := range []struct {
		platform    string
		accounts    []Account
		imageBytes  int64
		allowsVideo bool
		profiles    []string
	}{
		{PlatformHFsyAPI, []Account{account(PlatformHFsyAPI, "happywan-720-fixed-nv")}, 20_000_000, false, []string{"happywan"}},
		{PlatformHFsyAPI, []Account{account(PlatformHFsyAPI, "happywan-720"), account(PlatformHFsyAPI, "muse-video-2.0-edit")}, 20_000_000, true, []string{"happywan", "muse"}},
		{PlatformHFsyAPI, []Account{account(PlatformHFsyAPI, "sd-2.6-4k"), account(PlatformHFsyAPI, "kling-4.5-480")}, 200_000_000, false, []string{"seedance26", "kling"}},
		{PlatformHFsyAPI, []Account{account(PlatformHFsyAPI, "wan-3.0-480")}, 200_000_000, true, []string{"wan"}},
		{PlatformHFsyAPI, []Account{seedance}, 200_000_000, true, []string{"seedance25"}},
		{PlatformHFsyAPI, []Account{h3}, 20_000_000, false, []string{"h3"}},
		{PlatformHFsyAPI, []Account{seedance, h3}, 20_000_000, false, []string{"seedance25", "h3"}},
		{PlatformBailian, []Account{wan, h3}, 20_000_000, true, nil},
	} {
		rules, err := referenceUploadRules(tc.accounts, tc.platform, "public-video")
		require.NoError(t, err)
		if tc.platform == PlatformHFsyAPI {
			require.Len(t, rules.VideoCapabilities, len(tc.profiles))
			for i, profile := range rules.VideoCapabilities {
				require.Equal(t, tc.profiles[i], profile.Family)
				require.Equal(t, hfsyVideoModels[tc.accounts[i].GetMappedModel("public-video")].capabilities(), profile)
			}
			rules.VideoCapabilities = nil
		}
		require.Equal(t, VideoReferenceUploadRules{Platform: tc.platform, MaxImageBytes: tc.imageBytes, VideoAllowed: tc.allowsVideo, MediaProfiles: tc.profiles}, rules)
	}
	_, err := referenceUploadRules([]Account{seedance}, PlatformHFsyAPI, "undeclared")
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	_, err = referenceUploadRules([]Account{wan}, PlatformHFsyAPI, "public-video")
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
}
