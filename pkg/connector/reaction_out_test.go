package connector

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormatGVReactionText(t *testing.T) {
	// Captured from a reaction sent by Google Messages over SMS
	assert.Equal(t, "\u200a\u200b👍\u200b to “\u200aTest\u200a”\u200a", formatGVReactionText("👍", "Test"))
	assert.Equal(t, "\u200a\u200b🎉\u200b to “\u200aWe got\nthe house!\u200a”\u200a", formatGVReactionText("🎉", "We got\nthe house!\n"))
	assert.Equal(t, "Loved an image", formatGVMediaReactionText("❤️", "image/jpeg"))
	assert.Equal(t, "Reacted 🎉 to a video", formatGVMediaReactionText("🎉", "video/mp4"))
	assert.Equal(t, "Liked an attachment", formatGVMediaReactionText("👍", "application/pdf"))
}

func TestFormatGVReactionTextQuotesLongMessagesInFull(t *testing.T) {
	// Google Messages only attaches the reaction if the whole message is quoted
	long := strings.Repeat("é", 500)
	assert.Contains(t, formatGVReactionText("👍", long), "“\u200a"+long+"\u200a”")
}

func TestFormatGVReactionTextFitsInOneMessage(t *testing.T) {
	got := formatGVReactionText("👍", strings.Repeat("é", MaxTextLength))
	assert.LessOrEqual(t, len(got), MaxTextLength)
	assert.True(t, utf8.ValidString(got))
	assert.Contains(t, got, "é…\u200a”")
}

func TestEmojiAssetName(t *testing.T) {
	assert.Equal(t, "2764.png", emojiAssetName("❤️"))
	assert.Equal(t, "1f389.png", emojiAssetName("🎉"))
	assert.Equal(t, "2764-fe0f-200d-1f525.png", emojiAssetName("❤️‍🔥"))
}

func solidPNG(t *testing.T, w, h int, c color.Color) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestStampReaction(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "2764.png"), solidPNG(t, 72, 72, color.RGBA{R: 255, A: 255}), 0o600))
	out, err := stampReaction(solidPNG(t, 1600, 1200, color.RGBA{B: 255, A: 255}), "❤️", dir)
	require.NoError(t, err)
	img, format, err := image.Decode(bytes.NewReader(out))
	require.NoError(t, err)
	assert.Equal(t, "jpeg", format)
	assert.Equal(t, image.Pt(640, 480), img.Bounds().Size())
	// The emoji sits in the bottom right corner, the rest of the photo is untouched
	r, _, b, _ := img.At(640-80, 480-80).RGBA()
	assert.Greater(t, r>>8, uint32(200))
	assert.Less(t, b>>8, uint32(60))
	r, _, b, _ = img.At(40, 40).RGBA()
	assert.Less(t, r>>8, uint32(60))
	assert.Greater(t, b>>8, uint32(200))
}

func TestStampReactionWithoutAsset(t *testing.T) {
	_, err := stampReaction(solidPNG(t, 10, 10, color.White), "❤️", t.TempDir())
	assert.Error(t, err)
}

func TestApplyOrientation(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(0, 0, color.White)
	// Orientation 6 means the picture has to be turned 90 degrees clockwise
	turned := applyOrientation(img, 6)
	assert.Equal(t, image.Pt(2, 3), turned.Bounds().Size())
	r, _, _, _ := turned.At(1, 0).RGBA()
	assert.Equal(t, uint32(0xffff), r)
}

func TestJPEGOrientation(t *testing.T) {
	exif := []byte{0xff, 0xd8, 0xff, 0xe1, 0x00, 0x22, 'E', 'x', 'i', 'f', 0, 0,
		'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0, 0, 0, 0, 0, 0xff, 0xd9}
	assert.Equal(t, 6, jpegOrientation(exif))
	assert.Equal(t, 1, jpegOrientation(solidPNG(t, 2, 2, color.White)))
}
