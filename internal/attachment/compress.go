package attachment

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"

	_ "image/gif" // register the GIF decoder for DecodeConfig (InspectImage)

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register the webp decoder for DecodeConfig/Decode
)

// storageMaxDimension caps the long edge of saved images. It matches the
// Anthropic server-side downscale limit (1568), keeps OpenAI/Gemini tile
// counts small, and bounds the visual-token cost of native image input.
// Compression happens exactly once, at save time: the stored bytes are final,
// so every later re-encode for provider requests is byte-stable and the
// prompt-cache prefix never breaks.
const storageMaxDimension = 1568

// Storage compression guards against decompression surprises: a 20 MiB
// payload of flat color can decode to hundreds of MB of pixel buffers, so
// images beyond these bounds pass through untouched (mirroring the
// image_understand fast-mode limits).
const (
	maxSourceDimension = 32768
	maxSourcePixels    = 25_000_000
)

// CanDecodeImage bounds allocation before decoding pixels for storage or vision.
func CanDecodeImage(width, height int) bool {
	return width > 0 && height > 0 && width <= maxSourceDimension && height <= maxSourceDimension &&
		int64(width)*int64(height) <= maxSourcePixels
}

// ScaleDown preserves aspect ratio and leaves images within the limit untouched.
func ScaleDown(source image.Image, limit int) image.Image {
	b := source.Bounds()
	width, height := b.Dx(), b.Dy()
	if max(width, height) <= limit {
		return source
	}
	if width >= height {
		height, width = max(1, height*limit/width), limit
	} else {
		width, height = max(1, width*limit/height), limit
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), source, b, draw.Over, nil)
	return dst
}

// compressForStorage shrinks an image before it is written to disk. Animated
// GIFs, undecodable payloads, and already-compact JPEG/WebP within the
// dimension budget pass through unchanged; everything else is resized to the
// long-edge cap and re-encoded (opaque pixels as JPEG q85, transparency as
// PNG). Within the dimension limit, keep the original if encoding would grow it.
func compressForStorage(data []byte, ext string) ([]byte, string) {
	if ext == ".gif" {
		return data, ext
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || !CanDecodeImage(config.Width, config.Height) {
		return data, ext
	}
	needsResize := max(config.Width, config.Height) > storageMaxDimension
	if !needsResize && (ext == ".jpg" || ext == ".webp") {
		return data, ext
	}
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, ext
	}
	source = ScaleDown(source, storageMaxDimension)
	if imageIsOpaque(source) {
		var output bytes.Buffer
		if err := jpeg.Encode(&output, source, &jpeg.Options{Quality: 85}); err == nil {
			if needsResize || output.Len() < len(data) {
				return output.Bytes(), ".jpg"
			}
		}
		return data, ext
	}
	var output bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := encoder.Encode(&output, source); err == nil {
		if needsResize || output.Len() < len(data) {
			return output.Bytes(), ".png"
		}
	}
	return data, ext
}

func imageIsOpaque(img image.Image) bool {
	if v, ok := img.(interface{ Opaque() bool }); ok {
		return v.Opaque()
	}
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
				return false
			}
		}
	}
	return true
}

// InspectImage returns the storage MIME type and pixel dimensions of a saved
// image file. It reads only the header, so it is safe to call when building
// message metadata.
func InspectImage(path string) (mime string, width, height int, err error) {
	file, err := fs.OpenRegularFile(path)
	if err != nil {
		return "", 0, 0, fmt.Errorf("open image for inspection: %w", err)
	}
	defer cleanup.Close(file)
	config, format, err := image.DecodeConfig(file)
	if err != nil {
		return "", 0, 0, fmt.Errorf("inspect image %s: %w", path, err)
	}
	mime = formatToMime(format)
	if mime == "" {
		return "", 0, 0, fmt.Errorf("inspect image %s: unsupported format %q", path, format)
	}
	return mime, config.Width, config.Height, nil
}

func formatToMime(format string) string {
	switch format {
	case "png":
		return "image/png"
	case "jpeg":
		return "image/jpeg"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	}
	return ""
}
