package assets

import (
	"encoding/xml"
	"image/png"
	"io"
	"os"
	"strings"
	"testing"
)

const maxSVGBytes = 64 << 10

var allowedElements = map[string]bool{
	"svg": true, "g": true, "path": true, "rect": true, "circle": true,
	"ellipse": true, "line": true, "polyline": true, "polygon": true,
	"defs": true, "linearGradient": true, "radialGradient": true,
	"stop": true, "clipPath": true, "use": true, "symbol": true,
	"title": true, "desc": true,
}

var allowedAttrs = map[string]bool{
	"id": true, "viewBox": true, "width": true, "height": true,
	"x": true, "y": true, "x1": true, "y1": true, "x2": true, "y2": true,
	"cx": true, "cy": true, "r": true, "rx": true, "ry": true,
	"fx": true, "fy": true, "fr": true, "d": true, "points": true,
	"fill": true, "fill-opacity": true, "fill-rule": true,
	"stroke": true, "stroke-width": true, "stroke-linecap": true,
	"stroke-linejoin": true, "stroke-miterlimit": true,
	"stroke-dasharray": true, "stroke-dashoffset": true, "stroke-opacity": true,
	"opacity": true, "transform": true, "gradientUnits": true, "gradientTransform": true,
	"offset": true, "stop-color": true, "stop-opacity": true,
	"clipPathUnits": true, "clip-rule": true, "clip-path": true,
	"preserveAspectRatio": true, "href": true,
}

func TestIconSVGIsSanitizedAndValid(t *testing.T) {
	content := IconSVG
	if len(content) == 0 || len(content) > maxSVGBytes {
		t.Fatalf("icon.svg size=%d out of bounds (1..%d)", len(content), maxSVGBytes)
	}
	lower := strings.ToLower(content)
	cleaned := strings.ReplaceAll(lower, `xmlns="http://www.w3.org/2000/svg"`, "")
	for _, forbidden := range []string{"<script", "<foreignobject", "javascript:", "http://", "https://", "onclick=", "onload="} {
		if strings.Contains(cleaned, forbidden) {
			t.Fatalf("icon.svg contains forbidden token %q", forbidden)
		}
	}

	dec := xml.NewDecoder(strings.NewReader(content))
	rootSeen := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("icon.svg invalid XML: %v", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if !rootSeen {
			if se.Name.Local != "svg" {
				t.Fatalf("icon.svg root element = %q, want svg", se.Name.Local)
			}
			rootSeen = true
		}
		if !allowedElements[se.Name.Local] {
			t.Fatalf("icon.svg disallowed element %q", se.Name.Local)
		}
		for _, attr := range se.Attr {
			if attr.Name.Local == "xmlns" || attr.Name.Space == "xmlns" {
				continue
			}
			if strings.HasPrefix(strings.ToLower(attr.Name.Local), "on") {
				t.Fatalf("icon.svg event attribute %q not allowed", attr.Name.Local)
			}
			if !allowedAttrs[attr.Name.Local] {
				t.Fatalf("icon.svg disallowed attribute %q", attr.Name.Local)
			}
		}
	}
	if !rootSeen {
		t.Fatal("icon.svg is empty")
	}
}

func TestIconPNGTransparentAndCentered(t *testing.T) {
	f, err := os.Open("icon.png")
	if err != nil {
		t.Fatalf("open icon.png: %v", err)
	}
	defer f.Close()

	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode icon.png: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 256 || b.Dy() != 256 {
		t.Fatalf("icon.png dimensions = %dx%d, want 256x256", b.Dx(), b.Dy())
	}

	corners := [][2]int{
		{b.Min.X, b.Min.Y},
		{b.Max.X - 1, b.Min.Y},
		{b.Min.X, b.Max.Y - 1},
		{b.Max.X - 1, b.Max.Y - 1},
	}
	for _, pt := range corners {
		r, g, bl, a := img.At(pt[0], pt[1]).RGBA()
		if r != 0 || g != 0 || bl != 0 || a != 0 {
			t.Fatalf("corner (%d,%d) RGBA = (%d,%d,%d,%d), want fully transparent (0,0,0,0)", pt[0], pt[1], r, g, bl, a)
		}
	}

	minX, minY := b.Max.X, b.Max.Y
	maxX, maxY := b.Min.X-1, b.Min.Y-1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			_, _, _, a := img.At(x, y).RGBA()
			if a > 0 {
				if x < minX {
					minX = x
				}
				if x > maxX {
					maxX = x
				}
				if y < minY {
					minY = y
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if maxX < minX || maxY < minY {
		t.Fatal("icon.png is completely transparent (no non-transparent pixels found)")
	}
	left := minX - b.Min.X
	right := (b.Max.X - 1) - maxX
	top := minY - b.Min.Y
	bottom := (b.Max.Y - 1) - maxY
	if left <= 0 || right <= 0 || top <= 0 || bottom <= 0 {
		t.Fatalf("icon.png expected positive transparent margins, got L=%d R=%d T=%d B=%d", left, right, top, bottom)
	}
	diffH := left - right
	if diffH < 0 {
		diffH = -diffH
	}
	diffV := top - bottom
	if diffV < 0 {
		diffV = -diffV
	}
	if diffH > 2 || diffV > 2 {
		t.Fatalf("icon.png not centered within 2px tolerance: L=%d R=%d T=%d B=%d", left, right, top, bottom)
	}
}
