// mautrix-gvoice - A Matrix-Google Voice puppeting bridge.
// Copyright (C) 2026 Tulir Asokan
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

const (
	stampedPhotoSize    = 640
	maxStampSourcePixel = 50_000_000
	defaultEmojiDir     = "/usr/share/twemoji"
)

func emojiAssetDir() string {
	if dir := os.Getenv("GVOICE_EMOJI_DIR"); dir != "" {
		return dir
	}
	return defaultEmojiDir
}

// emojiAssetName returns the Twemoji file name for an emoji, or an empty string if it isn't one.
func emojiAssetName(emoji string) string {
	if emoji == "" || utf8.RuneCountInString(emoji) > 12 {
		return ""
	}
	if !strings.ContainsRune(emoji, '‍') {
		emoji = strings.ReplaceAll(emoji, "️", "")
	}
	var codes []string
	hasNonASCII := false
	for _, char := range emoji {
		hasNonASCII = hasNonASCII || char > 127
		codes = append(codes, strconv.FormatInt(int64(char), 16))
	}
	if !hasNonASCII {
		return ""
	}
	return strings.Join(codes, "-") + ".png"
}

// stampReaction makes a small JPEG copy of a photo with the emoji in a white circle in the bottom right corner.
func stampReaction(photo []byte, emoji, assetDir string) ([]byte, error) {
	name := emojiAssetName(emoji)
	if name == "" {
		return nil, errors.New("not an emoji")
	}
	asset, err := os.ReadFile(filepath.Join(assetDir, name))
	if err != nil {
		return nil, fmt.Errorf("no picture for emoji: %w", err)
	}
	badge, _, err := image.Decode(bytes.NewReader(asset))
	if err != nil {
		return nil, fmt.Errorf("failed to decode emoji picture: %w", err)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(photo))
	if err != nil {
		return nil, fmt.Errorf("failed to read photo: %w", err)
	} else if config.Width <= 0 || config.Height <= 0 || config.Width > maxStampSourcePixel/config.Height {
		return nil, fmt.Errorf("photo is too large (%dx%d)", config.Width, config.Height)
	}
	source, _, err := image.Decode(bytes.NewReader(photo))
	if err != nil {
		return nil, fmt.Errorf("failed to decode photo: %w", err)
	}
	width, height := source.Bounds().Dx(), source.Bounds().Dy()
	if longest := max(width, height); longest > stampedPhotoSize {
		width = max(1, width*stampedPhotoSize/longest)
		height = max(1, height*stampedPhotoSize/longest)
	}
	small := image.NewRGBA(image.Rect(0, 0, width, height))
	// Transparent areas become white, as JPEG has no transparency
	draw.Draw(small, small.Bounds(), image.White, image.Point{}, draw.Src)
	draw.CatmullRom.Scale(small, small.Bounds(), source, source.Bounds(), draw.Over, nil)
	canvas := applyOrientation(small, jpegOrientation(photo))

	size := canvas.Bounds().Size()
	diameter := max(8, min(size.X, size.Y)*3/10)
	margin := diameter / 8
	center := image.Pt(size.X-margin-diameter/2, size.Y-margin-diameter/2)
	fillCircle(canvas, center, diameter/2, color.White)
	emojiSize := diameter * 7 / 10
	emojiMin := center.Sub(image.Pt(emojiSize/2, emojiSize/2))
	draw.CatmullRom.Scale(canvas, image.Rectangle{Min: emojiMin, Max: emojiMin.Add(image.Pt(emojiSize, emojiSize))}, badge, badge.Bounds(), draw.Over, nil)

	var out bytes.Buffer
	if err = jpeg.Encode(&out, canvas, &jpeg.Options{Quality: 82}); err != nil {
		return nil, fmt.Errorf("failed to encode photo: %w", err)
	}
	return out.Bytes(), nil
}

func fillCircle(img *image.RGBA, center image.Point, radius int, fill color.Color) {
	r, g, b, _ := fill.RGBA()
	for y := center.Y - radius - 1; y <= center.Y+radius+1; y++ {
		for x := center.X - radius - 1; x <= center.X+radius+1; x++ {
			if !image.Pt(x, y).In(img.Bounds()) {
				continue
			}
			// Count subpixels inside the circle for a smooth edge
			inside := 0
			for sy := range 4 {
				for sx := range 4 {
					dx := float64(x-center.X) + (float64(sx)+0.5)/4 - 0.5
					dy := float64(y-center.Y) + (float64(sy)+0.5)/4 - 0.5
					if dx*dx+dy*dy <= float64(radius*radius) {
						inside++
					}
				}
			}
			if inside == 0 {
				continue
			}
			old := img.RGBAAt(x, y)
			mix := func(from uint8, to uint32) uint8 {
				return uint8((int(from)*(16-inside) + int(to>>8)*inside) / 16)
			}
			img.SetRGBA(x, y, color.RGBA{R: mix(old.R, r), G: mix(old.G, g), B: mix(old.B, b), A: 255})
		}
	}
}

// jpegOrientation reads the EXIF orientation of a JPEG, returning 1 (upright) if there is none.
func jpegOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	for pos := 2; pos+4 <= len(data) && data[pos] == 0xff && data[pos+1] != 0xda; {
		length := int(binary.BigEndian.Uint16(data[pos+2:]))
		end := pos + 2 + length
		if length < 2 || end > len(data) {
			break
		}
		segment := data[pos+4 : end]
		pos = end
		if data[end-length-1] != 0xe1 || !bytes.HasPrefix(segment, []byte("Exif\x00\x00")) {
			continue
		}
		return tiffOrientation(segment[6:])
	}
	return 1
}

func tiffOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.BigEndian
	if tiff[0] == 'I' {
		order = binary.LittleEndian
	}
	offset := int(order.Uint32(tiff[4:]))
	if offset < 0 || offset > len(tiff)-2 {
		return 1
	}
	count := int(order.Uint16(tiff[offset:]))
	for i := range count {
		entry := offset + 2 + i*12
		if entry+12 > len(tiff) {
			break
		}
		if order.Uint16(tiff[entry:]) == 0x0112 {
			if value := int(order.Uint16(tiff[entry+8:])); value >= 1 && value <= 8 {
				return value
			}
		}
	}
	return 1
}

func applyOrientation(img *image.RGBA, orientation int) *image.RGBA {
	if orientation <= 1 || orientation > 8 {
		return img
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	outW, outH := w, h
	if orientation >= 5 {
		outW, outH = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, outW, outH))
	for y := range h {
		for x := range w {
			var nx, ny int
			switch orientation {
			case 2:
				nx, ny = w-1-x, y
			case 3:
				nx, ny = w-1-x, h-1-y
			case 4:
				nx, ny = x, h-1-y
			case 5:
				nx, ny = y, x
			case 6:
				nx, ny = h-1-y, x
			case 7:
				nx, ny = h-1-y, w-1-x
			case 8:
				nx, ny = y, w-1-x
			}
			out.SetRGBA(nx, ny, img.RGBAAt(x, y))
		}
	}
	return out
}
