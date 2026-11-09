package ilink

import (
	"bytes"
	"crypto/rand"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func noisyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	if _, err := rand.Read(img.Pix); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestShrinkImageMakesLargeImagesSmallJPEGs(t *testing.T) {
	data := noisyPNG(t, 2000, 1200) // ~9 MB of noise: the worst case
	out, name := shrinkImage(data, "20261109-124833-image.png")
	if name != "20261109-124833-image.jpg" {
		t.Fatalf("name = %q", name)
	}
	if len(out) >= len(data) {
		t.Fatalf("not smaller: %d >= %d", len(out), len(data))
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("not a JPEG: %v", err)
	}
	b := img.Bounds()
	if b.Dx() > shrinkMaxSide || b.Dy() > shrinkMaxSide {
		t.Fatalf("still %dx%d", b.Dx(), b.Dy())
	}
	if ratio := float64(b.Dx()) / float64(b.Dy()); ratio < 1.6 || ratio > 1.7 {
		t.Fatalf("aspect ratio changed: %dx%d", b.Dx(), b.Dy())
	}
}

func TestShrinkImageLeavesSmallAndUnknownAlone(t *testing.T) {
	small := noisyPNG(t, 100, 100)
	if out, name := shrinkImage(small, "a.png"); !bytes.Equal(out, small) || name != "a.png" {
		t.Fatal("small image changed")
	}
	junk := bytes.Repeat([]byte{1, 2, 3}, 400<<10) // not an image
	if out, name := shrinkImage(junk, "a.webp"); !bytes.Equal(out, junk) || name != "a.webp" {
		t.Fatal("undecodable data changed")
	}
}

func TestShrinkImageFlattensTransparencyOnWhite(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4)) // fully transparent
	got := flatten(img).At(1, 1)
	if r, g, b, _ := got.RGBA(); r != 0xffff || g != 0xffff || b != 0xffff {
		t.Fatalf("transparent pixel became %v, want white", color.RGBAModel.Convert(got))
	}
}
