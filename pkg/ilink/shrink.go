package ilink

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif" // decoders for shrinkImage
	"image/jpeg"
	_ "image/png"
	"path/filepath"
	"strings"
)

// Large images fail iLink's CDN upload (HTTP 500 after a slow upload, seen
// from 1 MB up), and WeChat recompresses them anyway. Above
// shrinkAboveBytes an image is scaled to at most shrinkMaxSide pixels and
// re-encoded as JPEG, getting smaller until it fits shrinkTargetBytes.
const (
	shrinkAboveBytes  = 300 << 10
	shrinkTargetBytes = 500 << 10
	shrinkMaxSide     = 1600
)

// shrinkStep is one size an image is tried at: images above `above` bytes
// are scaled to each of sides in turn and re-encoded until under target.
type shrinkStep struct {
	above, target int
	sides         []int
}

// shrinkSteps are the CDN upload attempts for an image, each smaller than
// the last: the CDN fails now and then even at 500 KB, and a smaller
// retry goes through more often (WeChat shows ~1000 px anyway).
var shrinkSteps = []shrinkStep{
	{shrinkAboveBytes, shrinkTargetBytes, []int{shrinkMaxSide, 1280, 960}},
	{200 << 10, 250 << 10, []int{1080, 900}},
	{120 << 10, 150 << 10, []int{800, 640}},
}

// shrinkImage returns data unchanged when it is small, not a decodable
// image (WebP, HEIC…), or would not get smaller; otherwise a JPEG and the
// matching filename.
func shrinkImage(data []byte, filename string) ([]byte, string) {
	return shrinkImageTo(data, filename, shrinkSteps[0])
}

func shrinkImageTo(data []byte, filename string, st shrinkStep) ([]byte, string) {
	if len(data) <= st.above {
		return data, filename
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, filename
	}
	best := data
	for _, side := range st.sides {
		img := flatten(scaleDown(src, side))
		for _, q := range []int{82, 72, 62} {
			var buf bytes.Buffer
			if jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}) != nil {
				return data, filename
			}
			if buf.Len() < len(best) {
				best = buf.Bytes()
			}
			if buf.Len() <= st.target {
				return best, jpegName(filename)
			}
		}
	}
	if len(best) < len(data) {
		return best, jpegName(filename)
	}
	return data, filename
}

func jpegName(filename string) string {
	base := strings.TrimSuffix(filename, filepath.Ext(filename))
	if base == "" {
		base = "image"
	}
	return base + ".jpg"
}

// scaleDown shrinks img so its longer side is at most max, averaging the
// source pixels each target pixel covers (box filter). Smaller images are
// returned as they are.
func scaleDown(img image.Image, max int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= max && h <= max {
		return img
	}
	nw, nh := max, h*max/w
	if h > w {
		nw, nh = w*max/h, max
	}
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		y0, y1 := b.Min.Y+y*h/nh, b.Min.Y+(y+1)*h/nh
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := 0; x < nw; x++ {
			x0, x1 := b.Min.X+x*w/nw, b.Min.X+(x+1)*w/nw
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					c := color.NRGBAModel.Convert(img.At(sx, sy)).(color.NRGBA)
					r += uint64(c.R)
					g += uint64(c.G)
					bl += uint64(c.B)
					a += uint64(c.A)
					n++
				}
			}
			dst.SetNRGBA(x, y, color.NRGBA{uint8(r / n), uint8(g / n), uint8(bl / n), uint8(a / n)})
		}
	}
	return dst
}

// flatten puts the image on white: JPEG has no transparency.
func flatten(img image.Image) image.Image {
	b := img.Bounds()
	dst := image.NewRGBA(b)
	draw.Draw(dst, b, image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, b, img, b.Min, draw.Over)
	return dst
}
