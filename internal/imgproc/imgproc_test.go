package imgproc

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

var (
	red   = color.RGBA{255, 0, 0, 255}
	green = color.RGBA{0, 255, 0, 255}
	blue  = color.RGBA{0, 0, 255, 255}
	white = color.RGBA{255, 255, 255, 255}
)

// corners returns a w×h image with quadrants TL red, TR green, BL blue, BR white.
func corners(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := red
			switch {
			case x >= w/2 && y < h/2:
				c = green
			case x < w/2 && y >= h/2:
				c = blue
			case x >= w/2 && y >= h/2:
				c = white
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func near(a, b color.RGBA) bool {
	d := func(x, y uint8) bool { v := int(x) - int(y); return v > -40 && v < 40 }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B)
}

// at samples the centre of a quadrant: qx, qy in {0,1}.
func at(img *image.RGBA, qx, qy int) color.RGBA {
	b := img.Bounds()
	return img.RGBAAt(b.Dx()/4+qx*b.Dx()/2, b.Dy()/4+qy*b.Dy()/2)
}

func TestOrientAll(t *testing.T) {
	// Expected displayed colours [TL, TR, BL, BR] for a stored image with
	// TL red, TR green, BL blue, BR white.
	want := map[int][4]color.RGBA{
		1: {red, green, blue, white},
		2: {green, red, white, blue},
		3: {white, blue, green, red},
		4: {blue, white, red, green},
		5: {red, blue, green, white},
		6: {blue, red, white, green},
		7: {white, green, blue, red},
		8: {green, white, red, blue},
	}
	src := corners(40, 20)
	for o := 1; o <= 8; o++ {
		got := Orient(src, o)
		ew, eh := OrientedSize(40, 20, o)
		if got.Bounds().Dx() != ew || got.Bounds().Dy() != eh {
			t.Fatalf("o=%d size %v", o, got.Bounds())
		}
		g := [4]color.RGBA{at(got, 0, 0), at(got, 1, 0), at(got, 0, 1), at(got, 1, 1)}
		if g != want[o] {
			t.Errorf("o=%d got %v want %v", o, g, want[o])
		}
	}
}

func encode(t *testing.T, img image.Image) []byte {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestThumbnailsOrientation6And8(t *testing.T) {
	data := encode(t, corners(3200, 2000))
	img, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		o  int
		tl color.RGBA
		tr color.RGBA
	}{{6, blue, red}, {8, green, white}} {
		large, small := Thumbnails(img, c.o)
		if large.Bounds().Dx() != 1000 || large.Bounds().Dy() != 1600 {
			t.Fatalf("o=%d large %v", c.o, large.Bounds())
		}
		if small.Bounds().Dx() != 250 || small.Bounds().Dy() != 400 {
			t.Fatalf("o=%d small %v", c.o, small.Bounds())
		}
		for _, im := range []*image.RGBA{large, small} {
			if !near(at(im, 0, 0), c.tl) || !near(at(im, 1, 0), c.tr) {
				t.Errorf("o=%d corners %v %v", c.o, at(im, 0, 0), at(im, 1, 0))
			}
		}
	}
}

func TestNoUpscale(t *testing.T) {
	img := Fit(corners(300, 200), Large)
	if img.Bounds().Dx() != 300 || img.Bounds().Dy() != 200 {
		t.Fatalf("got %v", img.Bounds())
	}
}

func TestCheckRejects(t *testing.T) {
	var p bytes.Buffer
	png.Encode(&p, corners(4, 4))
	if _, err := Check(p.Bytes()); !errors.Is(err, ErrNotJPEG) {
		t.Errorf("png: %v", err)
	}
	if _, err := Check([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0}); !errors.Is(err, ErrBadImage) {
		t.Errorf("truncated: %v", err)
	}
	// A header claiming 10000×10000 (100 MP): rejected from the header alone.
	big := encode(t, corners(16, 16))
	i := bytes.Index(big, []byte{0xFF, 0xC0})
	if i < 0 {
		t.Fatal("no SOF0")
	}
	big[i+5], big[i+6] = 0x27, 0x10 // height 10000
	big[i+7], big[i+8] = 0x27, 0x10 // width 10000
	if _, err := Check(big); !errors.Is(err, ErrTooLarge) {
		t.Errorf("bomb: %v", err)
	}
	if _, err := Decode(big); !errors.Is(err, ErrTooLarge) {
		t.Errorf("bomb decode: %v", err)
	}
}

func TestWriteJPEG(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x_400.jpg")
	if err := WriteJPEG(p, corners(10, 10)); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("stat %v %v", st, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("temp files left: %d", len(ents))
	}
}

func TestShrinkFastPathMatchesGeneric(t *testing.T) {
	for _, ratio := range []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410} {
		yc := image.NewYCbCr(image.Rect(0, 0, 37, 23), ratio)
		// Smooth, unclamped values (averaging YCbCr equals averaging RGB only
		// when the conversion does not clip).
		for i := range yc.Y {
			yc.Y[i] = uint8(60 + i%100)
		}
		for i := range yc.Cb {
			yc.Cb[i], yc.Cr[i] = uint8(110+i%20), uint8(140-i%20)
		}
		fast := shrink(yc, 3)
		slow := shrink(image.Image(struct{ image.Image }{yc}), 3) // hides the type: generic path
		if fast.Bounds() != slow.Bounds() || fast.Bounds().Dx() != 13 || fast.Bounds().Dy() != 8 {
			t.Fatalf("%v bounds %v %v", ratio, fast.Bounds(), slow.Bounds())
		}
		for i := range fast.Pix {
			if d := int(fast.Pix[i]) - int(slow.Pix[i]); d > 6 || d < -6 {
				t.Fatalf("%v pix %d: %d vs %d", ratio, i, fast.Pix[i], slow.Pix[i])
			}
		}
	}
	g := image.NewGray(image.Rect(0, 0, 10, 10))
	if got := shrink(g, 4); got.Bounds().Dx() != 3 {
		t.Fatalf("gray %v", got.Bounds())
	}
}
