package gjf

import (
	"strings"
	"time"
)

const (
	StyleGoogle = "google"
	StyleAOSP   = "aosp"

	DefaultTimeoutSeconds = 15
	MinTimeoutSeconds     = 3
	MaxTimeoutSeconds     = 120
)

// Settings holds all user-configurable options for the google-java-format plugin.
type Settings struct {
	Enabled                   bool
	Style                     string
	SkipSortingImports        bool
	SkipRemovingUnusedImports bool
	SkipReflowingLongStrings  bool
	SkipJavadocFormatting     bool
	FormatOnSave              bool
	ExecutablePath            string
	JavaPath                  string
	TimeoutSeconds            int
}

// DefaultSettings returns the out-of-the-box configuration matching IntelliJ's
// google-java-format plugin defaults.
func DefaultSettings() Settings {
	return Settings{
		Enabled:        true,
		Style:          StyleGoogle,
		TimeoutSeconds: DefaultTimeoutSeconds,
	}
}

// NormalizeStyle canonicalizes style values to "google" or "aosp".
func NormalizeStyle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case StyleAOSP, "aosp (4 spaces)":
		return StyleAOSP
	default:
		return StyleGoogle
	}
}

// StyleLabel returns the human-readable style name for status bar and notifications.
func StyleLabel(style string) string {
	if NormalizeStyle(style) == StyleAOSP {
		return "AOSP"
	}
	return "Google"
}

// Normalize clamps bounds and trims whitespace on a Settings copy.
func (s Settings) Normalize() Settings {
	s.Style = NormalizeStyle(s.Style)
	s.ExecutablePath = strings.TrimSpace(s.ExecutablePath)
	s.JavaPath = strings.TrimSpace(s.JavaPath)
	if s.TimeoutSeconds == 0 {
		s.TimeoutSeconds = DefaultTimeoutSeconds
	}
	if s.TimeoutSeconds < MinTimeoutSeconds {
		s.TimeoutSeconds = MinTimeoutSeconds
	}
	if s.TimeoutSeconds > MaxTimeoutSeconds {
		s.TimeoutSeconds = MaxTimeoutSeconds
	}
	return s
}

// Timeout returns the normalized execution timeout duration.
func (s Settings) Timeout() time.Duration {
	return time.Duration(s.Normalize().TimeoutSeconds) * time.Second
}
