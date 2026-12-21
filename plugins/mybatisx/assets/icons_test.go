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
	"text": true, "tspan": true, "title": true, "desc": true,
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
	"preserveAspectRatio": true, "href": true, "data-tint": true, "data-themed": true,
}

func TestGutterAndLogoSVGsAreSafe(t *testing.T) {
	all := AllGutterSVGs()
	rawLogo, err := os.ReadFile("icon.svg")
	if err != nil {
		t.Fatalf("read icon.svg: %v", err)
	}
	all["icon.svg"] = string(rawLogo)

	for name, content := range all {
		if len(content) == 0 || len(content) > maxSVGBytes {
			t.Fatalf("%s: size=%d out of bounds (1..%d)", name, len(content), maxSVGBytes)
		}
		lower := strings.ToLower(content)
		for _, forbidden := range []string{"<script", "<foreignobject", "javascript:", "http://", "https://", "onclick=", "onload="} {
			// Skip standard xmlns="http://www.w3.org/2000/svg"
			cleaned := strings.ReplaceAll(lower, `xmlns="http://www.w3.org/2000/svg"`, "")
			if strings.Contains(cleaned, forbidden) {
				t.Fatalf("%s: contains forbidden token %q", name, forbidden)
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
				t.Fatalf("%s: invalid XML: %v", name, err)
			}
			se, ok := tok.(xml.StartElement)
			if !ok {
				continue
			}
			if !rootSeen {
				if se.Name.Local != "svg" {
					t.Fatalf("%s: root element = %q, want svg", name, se.Name.Local)
				}
				rootSeen = true
			}
			if !allowedElements[se.Name.Local] {
				t.Fatalf("%s: disallowed SVG element %q", name, se.Name.Local)
			}
			for _, attr := range se.Attr {
				if attr.Name.Local == "xmlns" || attr.Name.Space == "xmlns" {
					continue
				}
				if strings.HasPrefix(strings.ToLower(attr.Name.Local), "on") {
					t.Fatalf("%s: event attribute %q not allowed", name, attr.Name.Local)
				}
				if !allowedAttrs[attr.Name.Local] {
					t.Fatalf("%s: disallowed SVG attribute %q", name, attr.Name.Local)
				}
			}
		}
		if !rootSeen {
			t.Fatalf("%s: empty SVG", name)
		}
	}
}

func TestIconPNGIs256Transparent(t *testing.T) {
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
	_, _, _, a0 := img.At(0, 0).RGBA()
	if a0 != 0 {
		t.Fatalf("icon.png top-left corner alpha = %d, want 0 (transparent)", a0)
	}
}

func TestGutterIconsStyleSwitch(t *testing.T) {
	mBird, sBird := GutterIcons("bird")
	mClassic, sClassic := GutterIcons("classic")
	if mBird == "" || sBird == "" || mClassic == "" || sClassic == "" {
		t.Fatal("expected non-empty SVGs for both bird and classic styles")
	}
	if mBird == mClassic || sBird == sClassic {
		t.Fatal("expected distinct bird and classic gutter icons")
	}
}
