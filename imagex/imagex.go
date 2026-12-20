// Package imagex decodes uploaded images safely and makes their previews: JPEG, PNG, GIF or WebP,
// checked from the header before decoding (a small file can decode into gigabytes), at most
// Concurrency decoded at once, turned upright by the EXIF orientation, with the EXIF metadata
// (when the photo was taken, the camera, the lens, the exposure, the GPS position: ReadMeta).
// Previews are re-encoded (JPEG): they carry no metadata, so a published preview never leaks the
// position or the camera of the original.
//
//	img, err := imagex.Decode(ctx, data, imagex.Limits{MaxBytes: 30 << 20})
//	previews, err := img.Previews([]int{400, 1600}, imagex.DefaultQuality)
//
// A project encoding other formats (AVIF) uses Fit on img.Image itself.
package imagex

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"slices"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// DefaultMaxPixels: larger images are refused (a decompression bomb, not a photo).
	DefaultMaxPixels = 80_000_000
	// DefaultQuality of the JPEG previews.
	DefaultQuality = 85
	// Concurrency: the images decoded at once (each may take a few hundred MB).
	Concurrency = 2
)

// Errors of Decode (a form shows them: errors.Is).
var (
	ErrTooLarge = errors.New("imagex: the image is too large")
	ErrType     = errors.New("imagex: not a JPEG, PNG, GIF or WebP image")
	ErrInvalid  = errors.New("imagex: not a valid image")
)

// Formats Decode reads (image.DecodeConfig's names).
var Formats = []string{"jpeg", "png", "gif", "webp"}

// ContentTypes of the formats.
var ContentTypes = map[string]string{"jpeg": "image/jpeg", "png": "image/png", "gif": "image/gif", "webp": "image/webp"}

// Limits of Decode; zero values: no byte limit, DefaultMaxPixels, every format of Formats.
type Limits struct {
	MaxBytes  int
	MaxPixels int
	// Formats accepted (a subset of Formats, e.g. jpeg, png, webp); others are ErrType.
	Formats []string
}

// Config is what the header says (Probe).
type Config struct {
	Format        string // jpeg, png, gif, webp
	Width, Height int    // as stored (before the orientation)
}

// Probe reads the header only: the format and the size.
func Probe(data []byte) (Config, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		if errors.Is(err, image.ErrFormat) {
			return Config{}, ErrType
		}
		return Config{}, ErrInvalid
	}
	if ContentTypes[format] == "" {
		return Config{}, ErrType
	}
	return Config{format, cfg.Width, cfg.Height}, nil
}

// Image is a decoded image, upright.
type Image struct {
	image.Image
	Format        string
	Width, Height int // upright
	Meta          Meta
}

var sem = make(chan struct{}, Concurrency)

// Decode checks and decodes an upload.
func Decode(ctx context.Context, data []byte, l Limits) (*Image, error) {
	if l.MaxBytes > 0 && len(data) > l.MaxBytes {
		return nil, ErrTooLarge
	}
	if l.MaxPixels <= 0 {
		l.MaxPixels = DefaultMaxPixels
	}
	cfg, err := Probe(data)
	if err != nil {
		return nil, err
	}
	if len(l.Formats) > 0 && !slices.Contains(l.Formats, cfg.Format) {
		return nil, ErrType
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > l.MaxPixels {
		return nil, ErrTooLarge
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrInvalid
	}
	meta := ReadMeta(data)
	src = Orient(src, meta.Orientation)
	b := src.Bounds()
	return &Image{Image: src, Format: cfg.Format, Width: b.Dx(), Height: b.Dy(), Meta: meta}, nil
}

// Preview is a re-encoded JPEG of an image.
type Preview struct {
	Side          int // the longest side asked for
	Width, Height int
	Data          []byte
}

// JPEG is the image scaled down to fit side (never up; side 0: as is), as JPEG.
func (im *Image) JPEG(side, quality int) (Preview, error) {
	img := im.Image
	if side > 0 {
		img = Fit(img, side)
	}
	data, err := EncodeJPEG(img, quality)
	if err != nil {
		return Preview{}, err
	}
	b := img.Bounds()
	return Preview{Side: side, Width: b.Dx(), Height: b.Dy(), Data: data}, nil
}

// Previews are JPEGs for each side, largest first scaled from the image, each next from the
// previous one (faster, the same quality).
func (im *Image) Previews(sides []int, quality int) ([]Preview, error) {
	out := make([]Preview, len(sides))
	order := make([]int, len(sides))
	for i := range order {
		order[i] = i
	}
	// largest first
	for i := 1; i < len(order); i++ {
		for j := i; j > 0 && sides[order[j]] > sides[order[j-1]]; j-- {
			order[j], order[j-1] = order[j-1], order[j]
		}
	}
	src := im.Image
	for _, i := range order {
		src = Fit(src, sides[i])
		data, err := EncodeJPEG(src, quality)
		if err != nil {
			return nil, err
		}
		b := src.Bounds()
		out[i] = Preview{Side: sides[i], Width: b.Dx(), Height: b.Dy(), Data: data}
	}
	return out, nil
}

// Fit scales an image down so that its longer side is at most side (never up).
func Fit(src image.Image, side int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if side <= 0 || (w <= side && h <= side) {
		return src
	}
	if w >= h {
		h, w = max(1, (h*side+w/2)/w), side
	} else {
		w, h = max(1, (w*side+h/2)/h), side
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Src, nil)
	return dst
}

// Flatten puts an image with transparency on white (JPEG has none).
func Flatten(src image.Image) image.Image {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}

// EncodeJPEG encodes an image as JPEG (flattened on white; quality 0: DefaultQuality).
func EncodeJPEG(img image.Image, quality int) ([]byte, error) {
	if quality <= 0 || quality > 100 {
		quality = DefaultQuality
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, Flatten(img), &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Orient turns an image upright by its EXIF orientation (2–8: mirrored and/or rotated).
func Orient(src image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var nx, ny int
			switch o {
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
			dst.Set(nx, ny, src.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}
