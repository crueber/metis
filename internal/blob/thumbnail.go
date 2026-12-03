package blob

import (
	"bytes"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"strings"
)

const (
	// VariantThumbMaxEdge is the maximum width or height for ?size=thumb variants.
	VariantThumbMaxEdge = 400
	// VariantPreviewMaxEdge is the maximum width or height for ?size=preview variants.
	VariantPreviewMaxEdge = 1280
	// VariantJPEGQuality is the JPEG encoding quality for non-alpha image variants.
	VariantJPEGQuality = 85
)

// ErrVariantNotNeeded indicates the source image is already within maxEdge (no upscaling)
// or should be served in its original form (e.g., multi-frame animated GIF).
var ErrVariantNotNeeded = errors.New("image variant not needed")

// NormalizeVariantSize normalizes a requested variant size ("thumb" or "preview")
// and returns its canonical name, max edge in pixels, and whether it is a valid variant.
func NormalizeVariantSize(size string) (string, int, bool) {
	switch strings.ToLower(strings.TrimSpace(size)) {
	case "thumb":
		return "thumb", VariantThumbMaxEdge, true
	case "preview":
		return "preview", VariantPreviewMaxEdge, true
	default:
		return "", 0, false
	}
}

// IsResizableImageMIME reports whether mimeType is an allowed image MIME type.
func IsResizableImageMIME(mimeType string) bool {
	norm, err := normalizeMIME(mimeType)
	if err != nil {
		return false
	}
	switch norm {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

// VariantStorageKey returns "variants/<size>/<aa>/<bb>/<sha256>" for valid inputs,
// or "" if size or sha256Hex is invalid.
func VariantStorageKey(size, sha256Hex string) string {
	normSize, _, ok := NormalizeVariantSize(size)
	if !ok {
		return ""
	}
	base := StorageKey(sha256Hex)
	if base == "" {
		return ""
	}
	return "variants/" + normSize + "/" + base
}

// GenerateImageVariant decodes src, validates pixel bounds against MaxImageSide and
// MaxImagePixels, downscales preserving aspect ratio via bilinear interpolation when
// max(width, height) > maxEdge, and encodes a metadata-stripped PNG (when source is PNG
// or contains alpha transparency) or JPEG (quality 85).
//
// If max(width, height) <= maxEdge or the image is a multi-frame animated GIF, it
// returns ErrVariantNotNeeded so callers can serve the original blob without upscaling.
func GenerateImageVariant(src io.Reader, mimeType string, maxEdge int) ([]byte, string, error) {
	if src == nil || maxEdge <= 0 {
		return nil, "", ErrInvalidImage
	}
	normMIME, err := normalizeMIME(mimeType)
	if err != nil {
		return nil, "", ErrUnsupportedMediaType
	}
	if normMIME != "" && !IsResizableImageMIME(normMIME) {
		return nil, "", ErrUnsupportedMediaType
	}

	var headBuf bytes.Buffer
	cfg, format, err := image.DecodeConfig(io.TeeReader(src, &headBuf))
	if err != nil {
		return nil, "", err
	}
	if err := checkImageBounds(cfg.Width, cfg.Height); err != nil {
		return nil, "", err
	}
	if cfg.Width <= maxEdge && cfg.Height <= maxEdge {
		return nil, "", ErrVariantNotNeeded
	}

	fullSrc := io.MultiReader(&headBuf, src)
	var img image.Image
	if strings.EqualFold(format, "gif") || normMIME == "image/gif" {
		g, gerr := gif.DecodeAll(fullSrc)
		if gerr != nil || len(g.Image) == 0 {
			return nil, "", ErrInvalidImage
		}
		if len(g.Image) > 1 {
			return nil, "", ErrVariantNotNeeded
		}
		img = g.Image[0]
		format = "gif"
	} else {
		var decFmt string
		img, decFmt, err = image.Decode(fullSrc)
		if err != nil {
			return nil, "", err
		}
		if format == "" {
			format = decFmt
		}
	}

	bounds := img.Bounds()
	srcW := bounds.Dx()
	srcH := bounds.Dy()
	if err := checkImageBounds(srcW, srcH); err != nil {
		return nil, "", err
	}
	if srcW <= maxEdge && srcH <= maxEdge {
		return nil, "", ErrVariantNotNeeded
	}

	dstW, dstH := fitWithinMaxEdge(srcW, srcH, maxEdge)
	dst := downscaleBilinear(img, dstW, dstH)

	hasAlpha := imageHasAlpha(img)
	usePNG := normMIME == "image/png" || strings.EqualFold(format, "png") || hasAlpha

	var out bytes.Buffer
	if usePNG {
		if err := png.Encode(&out, dst); err != nil {
			return nil, "", err
		}
		return out.Bytes(), "image/png", nil
	}
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: VariantJPEGQuality}); err != nil {
		return nil, "", err
	}
	return out.Bytes(), "image/jpeg", nil
}

func fitWithinMaxEdge(srcW, srcH, maxEdge int) (int, int) {
	var dstW, dstH int
	if srcW >= srcH {
		dstW = maxEdge
		dstH = int(math.Round(float64(srcH) * float64(maxEdge) / float64(srcW)))
	} else {
		dstH = maxEdge
		dstW = int(math.Round(float64(srcW) * float64(maxEdge) / float64(srcH)))
	}
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}
	return dstW, dstH
}

func downscaleBilinear(src image.Image, dstW, dstH int) *image.NRGBA {
	bounds := src.Bounds()
	srcW := bounds.Dx()
	srcH := bounds.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))

	for dy := 0; dy < dstH; dy++ {
		gy := (float64(dy)+0.5)*float64(srcH)/float64(dstH) - 0.5
		if gy < 0 {
			gy = 0
		} else if maxY := float64(srcH - 1); gy > maxY {
			gy = maxY
		}
		y0 := int(gy)
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		wy := gy - float64(y0)
		wy0 := 1 - wy
		sy0 := bounds.Min.Y + y0
		sy1 := bounds.Min.Y + y1

		for dx := 0; dx < dstW; dx++ {
			gx := (float64(dx)+0.5)*float64(srcW)/float64(dstW) - 0.5
			if gx < 0 {
				gx = 0
			} else if maxX := float64(srcW - 1); gx > maxX {
				gx = maxX
			}
			x0 := int(gx)
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			wx := gx - float64(x0)
			wx0 := 1 - wx
			sx0 := bounds.Min.X + x0
			sx1 := bounds.Min.X + x1

			r00, g00, b00, a00 := src.At(sx0, sy0).RGBA()
			r10, g10, b10, a10 := src.At(sx1, sy0).RGBA()
			r01, g01, b01, a01 := src.At(sx0, sy1).RGBA()
			r11, g11, b11, a11 := src.At(sx1, sy1).RGBA()

			w00 := wx0 * wy0
			w10 := wx * wy0
			w01 := wx0 * wy
			w11 := wx * wy

			a := float64(a00)*w00 + float64(a10)*w10 + float64(a01)*w01 + float64(a11)*w11
			off := dst.PixOffset(dx, dy)
			if a <= 0.5 {
				dst.Pix[off] = 0
				dst.Pix[off+1] = 0
				dst.Pix[off+2] = 0
				dst.Pix[off+3] = 0
				continue
			}

			r := float64(r00)*w00 + float64(r10)*w10 + float64(r01)*w01 + float64(r11)*w11
			g := float64(g00)*w00 + float64(g10)*w10 + float64(g01)*w01 + float64(g11)*w11
			b := float64(b00)*w00 + float64(b10)*w10 + float64(b01)*w01 + float64(b11)*w11

			dst.Pix[off] = clampUint8(math.Round(r * 255.0 / a))
			dst.Pix[off+1] = clampUint8(math.Round(g * 255.0 / a))
			dst.Pix[off+2] = clampUint8(math.Round(b * 255.0 / a))
			dst.Pix[off+3] = clampUint8(math.Round(a / 257.0))
		}
	}

	return dst
}

func imageHasAlpha(img image.Image) bool {
	type opaquer interface {
		Opaque() bool
	}
	if op, ok := img.(opaquer); ok {
		return !op.Opaque()
	}
	return false
}

func clampUint8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v)
}
