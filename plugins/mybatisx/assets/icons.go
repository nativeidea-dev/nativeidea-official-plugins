package assets

import (
	_ "embed"
	"strings"
)

//go:embed mapper_bird.svg
var MapperBirdSVG string

//go:embed statement_bird.svg
var StatementBirdSVG string

//go:embed mapper_classic.svg
var MapperClassicSVG string

//go:embed statement_classic.svg
var StatementClassicSVG string

// GutterIcons returns the pair of (mapper, statement) sanitized SVG icons for the requested style.
func GutterIcons(style string) (mapperSVG, statementSVG string) {
	if strings.EqualFold(strings.TrimSpace(style), "classic") {
		return MapperClassicSVG, StatementClassicSVG
	}
	return MapperBirdSVG, StatementBirdSVG
}

// AllGutterSVGs returns all embedded gutter icon SVGs keyed by asset filename.
func AllGutterSVGs() map[string]string {
	return map[string]string{
		"mapper_bird.svg":       MapperBirdSVG,
		"statement_bird.svg":    StatementBirdSVG,
		"mapper_classic.svg":    MapperClassicSVG,
		"statement_classic.svg": StatementClassicSVG,
	}
}
