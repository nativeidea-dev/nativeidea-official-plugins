package assets

import (
	"encoding/xml"
	"io"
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

func TestAllSVGsAreSanitizedAndValid(t *testing.T) {
	all := AllSVGs()
	if len(all) < 10 {
		t.Fatalf("expected at least 10 SVG assets, got %d", len(all))
	}

	for name, content := range all {
		if len(content) == 0 || len(content) > maxSVGBytes {
			t.Fatalf("%s: size=%d out of bounds (1..%d)", name, len(content), maxSVGBytes)
		}
		lower := strings.ToLower(content)
		cleaned := strings.ReplaceAll(lower, `xmlns="http://www.w3.org/2000/svg"`, "")
		for _, forbidden := range []string{"<script", "<foreignobject", "javascript:", "http://", "https://", "onclick=", "onload="} {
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

func TestNodeIconLookup(t *testing.T) {
	kinds := []string{"datasource", "schema", "table", "view", "column", "key", "index", "routine", "run", "unknown"}
	for _, k := range kinds {
		svg := NodeIcon(k)
		if !strings.Contains(svg, "<svg") {
			t.Fatalf("NodeIcon(%q) returned invalid SVG", k)
		}
	}
}
