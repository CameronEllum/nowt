package attachments

import (
	"bytes"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"

	fhruntime "freehand/internal/runtime"
	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

const (
	InputMax   = 20_000_000
	ImagesMax  = 8
	OutputMax  = 4_000_000
	OutputMin  = 1024
	MaxPixels  = 40_000_000
	MaxDim     = 4096
)

// Budget computes the effective per-image output byte limit from config.
func Budget(cfg map[string]any) int {
	b := fhruntime.CfgInt(cfg, "image_max_bytes", OutputMax)
	if b < OutputMin {
		return OutputMin
	}
	if b > OutputMax {
		return OutputMax
	}
	return b
}

// Prepare validates an image attachment and downscales via pure-Go Lanczos if it exceeds budget.
func Prepare(data []byte, name string, budget int) ([]byte, string, error) {
	if len(data) == 0 {
		return nil, "", fmt.Errorf("%s is empty", name)
	}
	if len(data) > InputMax {
		return nil, "", fmt.Errorf("%s exceeds 20 MB input limit", name)
	}
	mime := fhruntime.ImageMIME(data)
	if mime == "" {
		return nil, "", fmt.Errorf("%s is not a supported image (PNG, JPEG, GIF, or WebP)", name)
	}
	if budget < OutputMin {
		budget = OutputMin
	}
	if len(data) <= budget {
		return data, mime, nil
	}

	var img image.Image
	var err error
	switch mime {
	case "image/png":
		img, err = png.Decode(bytes.NewReader(data))
	case "image/jpeg":
		img, err = jpeg.Decode(bytes.NewReader(data))
	case "image/gif":
		img, err = gif.Decode(bytes.NewReader(data))
	case "image/webp":
		img, err = webp.Decode(bytes.NewReader(data))
	}
	if err != nil {
		return nil, "", fmt.Errorf("could not decode %s: %w", name, err)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w*h > MaxPixels {
		return nil, "", fmt.Errorf("%s exceeds 40 megapixels", name)
	}

	curW, curH := w, h
	if curW > MaxDim || curH > MaxDim {
		scale := float64(MaxDim) / float64(curW)
		if float64(MaxDim)/float64(curH) < scale {
			scale = float64(MaxDim) / float64(curH)
		}
		curW = int(float64(curW) * scale)
		curH = int(float64(curH) * scale)
	}

	for pass := 0; pass < 8; pass++ {
		if curW < 16 {
			curW = 16
		}
		if curH < 16 {
			curH = 16
		}
		dst := image.NewRGBA(image.Rect(0, 0, curW, curH))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)

		var outBuf bytes.Buffer
		if mime == "image/png" {
			err = png.Encode(&outBuf, dst)
		} else {
			err = jpeg.Encode(&outBuf, dst, &jpeg.Options{Quality: 85 - pass*5})
			if err == nil {
				mime = "image/jpeg"
			}
		}
		if err == nil && outBuf.Len() <= budget {
			return outBuf.Bytes(), mime, nil
		}
		curW = int(float64(curW) * 0.72)
		curH = int(float64(curH) * 0.72)
	}
	return nil, "", fmt.Errorf("could not shrink %s under %d bytes", strings.TrimSpace(name), budget)
}
