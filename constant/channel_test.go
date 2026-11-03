package constant

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGetChannelBaseURLIsBoundsSafe(t *testing.T) {
	assert.Empty(t, GetChannelBaseURL(ChannelTypeTaskPlugin))
	assert.Empty(t, GetChannelBaseURL(9999))
}

func TestChannelTypeVolcAssetsIDAndCount(t *testing.T) {
	assert.Equal(t, 62, ChannelTypeVLLM)
	assert.Equal(t, 63, ChannelTypeSGLang)
	assert.Equal(t, 64, ChannelTypeVolcAssets)
	assert.Equal(t, ChannelTypeVolcAssets, ChannelTypeDummy)
}

func TestChannelTypeVolcAssetsMetadata(t *testing.T) {
	assert.Equal(t, "VolcAssets", GetChannelTypeName(ChannelTypeVolcAssets))
	if assert.Len(t, ChannelBaseURLs, ChannelTypeVolcAssets+1) {
		assert.Empty(t, GetChannelBaseURL(ChannelTypeVolcAssets), "base URL is selected by the protocol profile")
	}
}
