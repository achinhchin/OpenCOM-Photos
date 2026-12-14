// Package imgproc validates uploaded JPEGs and makes oriented thumbnails.
//
// Only the stdlib image/jpeg decoder is used (called directly, never through
// image.Decode), so no other format's decoder can be reached from uploads.
package imgproc

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"

	"golang.org/x/image/draw"
)

const (
	MaxPixels = 60_000_000 // reject larger images before a full decode
	Quality   = 82
	Large     = 1600 // long side of <id>_1600.jpg
	Small     = 400  // long side of <id>_400.jpg
)

var (
	ErrNotJPEG  = errors.New("not a JPEG file")
	ErrTooLarge = errors.New("image is larger than 60 megapixels")
	ErrBadImage = errors.New("cannot read image")
)

// Check verifies the JPEG magic bytes and reads the header only. It rejects
// zero-sized and over-MaxPixels images.
func Check(b []byte) (image.Config, error) {
	if len(b) < 3 || b[0] != 0xFF || b[1] != 0xD8 || b[2] != 0xFF {
		return image.Config{}, ErrNotJPEG
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return image.Config{}, fmt.Errorf("%w: %v", ErrBadImage, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return image.Config{}, ErrBadImage
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return image.Config{}, ErrTooLarge
	}
	return cfg, nil
}

// Decode runs Check and then decodes the full image.
func Decode(b []byte) (image.Image, error) {
	if _, err := Check(b); err != nil {
		return nil, err
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadImage, err)
	}
	return img, nil
}

// OrientedSize returns the displayed size for EXIF orientation o.
func OrientedSize(w, h, o int) (int, int) {
	if o >= 5 && o <= 8 {
		return h, w
	}
	return w, h
}

// Fit scales src so its long side is at most long (never upscales). Large
// sources are first box-averaged by an integer factor (fast, no aliasing),
// then resampled with Catmull-Rom.
func Fit(src image.Image, long int) *image.RGBA {
	if k := max(src.Bounds().Dx(), src.Bounds().Dy()) / long; k >= 2 {
		src = shrink(src, k)
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w >= h && w > long {
		w, h = long, max(1, int(int64(h)*int64(long)/int64(w)))
	} else if h > w && h > long {
		w, h = max(1, int(int64(w)*int64(long)/int64(h))), long
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if w == b.Dx() && h == b.Dy() {
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	} else {
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	}
	return dst
}

// shrink averages each k×k block of src into one pixel (edge blocks may be
// partial). *image.YCbCr, the usual JPEG result, takes a fast path.
func shrink(src image.Image, k int) *image.RGBA {
	if yc, ok := src.(*image.YCbCr); ok && yc.Rect.Min.X >= 0 && yc.Rect.Min.Y >= 0 {
		if hs, vs, ok := chromaShift(yc.SubsampleRatio); ok {
			return shrinkYCbCr(yc, k, hs, vs)
		}
	}
	b := src.Bounds()
	w, h := (b.Dx()+k-1)/k, (b.Dy()+k-1)/k
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for oy := 0; oy < h; oy++ {
		y0, y1 := b.Min.Y+oy*k, min(b.Min.Y+(oy+1)*k, b.Max.Y)
		for ox := 0; ox < w; ox++ {
			x0, x1 := b.Min.X+ox*k, min(b.Min.X+(ox+1)*k, b.Max.X)
			var r, g, bl, a, n uint32
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					c := color.RGBAModel.Convert(src.At(x, y)).(color.RGBA)
					r, g, bl, a = r+uint32(c.R), g+uint32(c.G), bl+uint32(c.B), a+uint32(c.A)
					n++
				}
			}
			i := dst.PixOffset(ox, oy)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = uint8(r/n), uint8(g/n), uint8(bl/n), uint8(a/n)
		}
	}
	return dst
}

func chromaShift(r image.YCbCrSubsampleRatio) (hs, vs uint, ok bool) {
	switch r {
	case image.YCbCrSubsampleRatio444:
		return 0, 0, true
	case image.YCbCrSubsampleRatio422:
		return 1, 0, true
	case image.YCbCrSubsampleRatio420:
		return 1, 1, true
	case image.YCbCrSubsampleRatio440:
		return 0, 1, true
	case image.YCbCrSubsampleRatio411:
		return 2, 0, true
	case image.YCbCrSubsampleRatio410:
		return 2, 1, true
	}
	return 0, 0, false
}

// shrinkYCbCr averages Y, Cb and Cr per block, then converts once per output
// pixel (the conversion is affine, so this equals averaging RGB up to clamping).
func shrinkYCbCr(yc *image.YCbCr, k int, hs, vs uint) *image.RGBA {
	b := yc.Rect
	w, h := (b.Dx()+k-1)/k, (b.Dy()+k-1)/k
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	cx0, cy0 := b.Min.X>>hs, b.Min.Y>>vs
	sy, scb, scr := make([]uint32, w), make([]uint32, w), make([]uint32, w)
	cnt := make([]uint32, w)
	for oy := 0; oy < h; oy++ {
		clear(sy)
		clear(scb)
		clear(scr)
		clear(cnt)
		y0, y1 := b.Min.Y+oy*k, min(b.Min.Y+(oy+1)*k, b.Max.Y)
		for y := y0; y < y1; y++ {
			yrow := yc.Y[(y-b.Min.Y)*yc.YStride:]
			crow := ((y >> vs) - cy0) * yc.CStride
			cb, cr := yc.Cb[crow:], yc.Cr[crow:]
			for ox := 0; ox < w; ox++ {
				x0, x1 := b.Min.X+ox*k, min(b.Min.X+(ox+1)*k, b.Max.X)
				var ty, tb, tr uint32
				for x := x0; x < x1; x++ {
					ci := (x >> hs) - cx0
					ty += uint32(yrow[x-b.Min.X])
					tb += uint32(cb[ci])
					tr += uint32(cr[ci])
				}
				sy[ox] += ty
				scb[ox] += tb
				scr[ox] += tr
				cnt[ox] += uint32(x1 - x0)
			}
		}
		p := dst.Pix[oy*dst.Stride:]
		for ox := 0; ox < w; ox++ {
			n := cnt[ox]
			r, g, bl := color.YCbCrToRGB(uint8(sy[ox]/n), uint8(scb[ox]/n), uint8(scr[ox]/n))
			p[ox*4], p[ox*4+1], p[ox*4+2], p[ox*4+3] = r, g, bl, 255
		}
	}
	return dst
}

// Orient returns img transformed for EXIF orientation o (1..8); other values
// return img unchanged.
func Orient(img *image.RGBA, o int) *image.RGBA {
	if o < 2 || o > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := OrientedSize(w, h, o)
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		so := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2: // mirror horizontal
				dx, dy = w-1-x, y
			case 3: // rotate 180
				dx, dy = w-1-x, h-1-y
			case 4: // mirror vertical
				dx, dy = x, h-1-y
			case 5: // transpose
				dx, dy = y, x
			case 6: // rotate 90 clockwise
				dx, dy = h-1-y, x
			case 7: // transverse
				dx, dy = h-1-y, w-1-x
			case 8: // rotate 90 counter-clockwise
				dx, dy = y, w-1-x
			}
			do := dst.PixOffset(dx, dy)
			copy(dst.Pix[do:do+4], img.Pix[so+4*x:so+4*x+4])
		}
	}
	return dst
}

// Thumbnails makes the Large and Small oriented thumbnails from a decoded
// image. It scales first and orients the small result, so a 60 MP photo is
// never copied at full size.
func Thumbnails(src image.Image, orientation int) (large, small *image.RGBA) {
	large = Orient(Fit(src, Large), orientation)
	small = Fit(large, Small)
	return large, small
}

// WriteJPEG encodes img to path atomically (temp file in the same directory,
// then rename), file mode 600.
func WriteJPEG(path string, img image.Image) error {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: Quality}); err != nil {
		return err
	}
	return WriteFile(path, buf.Bytes())
}

// WriteFile writes data to path atomically with mode 600.
func WriteFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		ok = true
		return err
	}
	ok = true
	return nil
}
