package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif" // registers the format; the first frame is used
	"image/jpeg"
	"image/png"
	"math"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the format
)

const (
	// MaxFileBytes, MaxSide and maxDecoded bound what is accepted for one image. A small
	// file can hold a very large picture, so the memory of its pixels counts as well.
	MaxFileBytes = 5 << 20
	MaxSide      = 6000
	maxDecoded   = 100 << 20 // 26 megapixels, or 13 with 16 bits per colour
	jpegQuality  = 85
)

// sizes are the stored copies, by their longest side, the largest first. A
// smaller original is never enlarged.
var sizes = []struct {
	name string
	side int
}{{"large", 1600}, {"medium", 800}, {"thumb", 320}}

var (
	errUnsupported = errors.New("media: not a JPEG, PNG, WebP or GIF image")
	errTooLarge    = errors.New("media: the image has too many pixels")
)

// decoding allows one image at a time: a decoded image of the largest size takes
// 100 MB.
var decoding = make(chan struct{}, 1)

type rendition struct {
	name          string
	width, height int
	body          []byte
}

type picture struct {
	extension, contentType string
	renditions             []rendition // the largest first
}

// check looks only at the head of a file, which costs little.
func check(file []byte) (format string, err error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(file))
	if err != nil {
		return "", errUnsupported
	}
	if config.Width > MaxSide || config.Height > MaxSide || config.Width < 1 || config.Height < 1 {
		return "", errTooLarge
	}
	perPixel := bytesPerPixel(config.ColorModel)
	if format == "jpeg" {
		passes, ok := jpegBytes(file)
		if !ok {
			return "", errUnsupported
		}
		perPixel = max(perPixel, passes)
	}
	if config.Width*config.Height*perPixel > maxDecoded {
		return "", errTooLarge
	}
	return format, nil
}

// render checks an uploaded file and makes the stored copies. They are encoded
// again from the pixels, so nothing else in the file, such as the place a photo
// was taken, is published.
func render(ctx context.Context, file []byte) (picture, error) {
	format, err := check(file)
	if err != nil {
		return picture{}, err
	}
	select {
	case decoding <- struct{}{}:
		defer func() { <-decoding }()
	case <-ctx.Done():
		return picture{}, ctx.Err()
	}
	source, _, err := image.Decode(bytes.NewReader(file))
	if err != nil {
		return picture{}, errUnsupported
	}
	orientation := 1
	if format == "jpeg" {
		orientation = exifOrientation(file)
	}
	var out picture
	for i, size := range sizes {
		scaled := shrink(source, size.side)
		if i == 0 {
			scaled = orient(scaled, orientation)
			out.extension, out.contentType = "jpg", "image/jpeg"
			if !scaled.Opaque() {
				out.extension, out.contentType = "png", "image/png"
			}
		}
		source = scaled // the next, smaller copy is made from this one
		var body bytes.Buffer
		if out.extension == "png" {
			err = png.Encode(&body, scaled)
		} else {
			err = jpeg.Encode(&body, scaled, &jpeg.Options{Quality: jpegQuality})
		}
		if err != nil {
			return picture{}, fmt.Errorf("media: encode %s: %w", size.name, err)
		}
		bounds := scaled.Bounds()
		out.renditions = append(out.renditions, rendition{size.name, bounds.Dx(), bounds.Dy(), body.Bytes()})
	}
	return out, nil
}

func bytesPerPixel(model color.Model) int {
	switch model {
	case color.RGBA64Model, color.NRGBA64Model:
		return 8
	case color.Gray16Model:
		return 2
	case color.GrayModel:
		return 1
	}
	return 4
}

// maxScans is far above what programs write; every scan costs a pass over the picture.
const maxScans = 100

// jpegBytes is what the decoder needs per pixel for a JPEG that is sent in several
// passes, and 0 for any other: it keeps every coefficient in 4 bytes until the last pass,
// besides the pixels. ok is false for a file without a frame or with too many passes. It
// skips what the decoder skips.
func jpegBytes(file []byte) (perPixel int, ok bool) {
	if bytes.Count(file, []byte{0xFF, 0xDA}) > maxScans {
		return 0, false
	}
	for i := 2; i+4 <= len(file); {
		if file[i] != 0xFF {
			i++
			continue
		}
		marker := file[i+1]
		switch {
		case marker == 0xFF: // padding
			i++
			continue
		case marker == 0x00, marker >= 0xD0 && marker <= 0xD7: // no segment follows
			i += 2
			continue
		case marker == 0xC2: // several passes
			frame := file[i+4:]
			if len(frame) < 6 || len(frame) < 6+3*int(frame[5]) {
				return 0, false
			}
			// Colour is often stored with fewer samples than brightness.
			samples, most := 0, 1
			for c := range int(frame[5]) {
				h, v := int(frame[6+3*c+1]>>4), int(frame[6+3*c+1]&15)
				samples, most = samples+h*v, max(most, h*v)
			}
			return (samples*5 + most - 1) / most, true
		case marker == 0xC0, marker == 0xC1:
			return 0, true
		}
		i += 2 + (int(file[i+2])<<8 | int(file[i+3]))
	}
	return 0, false
}

// shrink halves the image until one more step is enough. Each step blends the four
// nearest pixels, which is an exact average at one half, and needs no memory besides
// the result; a scaler of higher order would take 300 MB for a large photo.
func shrink(source image.Image, side int) *image.RGBA {
	bounds := source.Bounds()
	scale := math.Min(1, float64(side)/float64(max(bounds.Dx(), bounds.Dy())))
	width := max(1, int(math.Round(float64(bounds.Dx())*scale)))
	height := max(1, int(math.Round(float64(bounds.Dy())*scale)))
	for {
		bounds = source.Bounds()
		w, h := max(width, bounds.Dx()/2), max(height, bounds.Dy()/2)
		out := image.NewRGBA(image.Rect(0, 0, w, h))
		if w == bounds.Dx() && h == bounds.Dy() {
			draw.Draw(out, out.Bounds(), source, bounds.Min, draw.Src)
		} else {
			draw.ApproxBiLinear.Scale(out, out.Bounds(), source, bounds, draw.Src, nil)
		}
		if w == width && h == height {
			return out
		}
		source = out
	}
}

// orient turns an image the way its EXIF orientation says (1 to 8).
func orient(source *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return source
	}
	w, h := source.Bounds().Dx(), source.Bounds().Dy()
	width, height := w, h
	if orientation >= 5 {
		width, height = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range h {
		for x := range w {
			var tx, ty int
			switch orientation {
			case 2:
				tx, ty = w-1-x, y
			case 3:
				tx, ty = w-1-x, h-1-y
			case 4:
				tx, ty = x, h-1-y
			case 5:
				tx, ty = y, x
			case 6:
				tx, ty = h-1-y, x
			case 7:
				tx, ty = h-1-y, w-1-x
			case 8:
				tx, ty = y, w-1-x
			}
			out.SetRGBA(tx, ty, source.RGBAAt(x, y))
		}
	}
	return out
}
