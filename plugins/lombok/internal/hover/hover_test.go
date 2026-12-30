package hover

import (
	"strings"
	"testing"

	"github.com/nativeidea-dev/nativeidea-plugin-sdk/pkg/pluginapi"

	"github.com/nativeidea-dev/nativeidea-official-plugins/plugins/lombok/internal/config"
)

func TestHoverJavaLombokAnnotationsAndConfig(t *testing.T) {
	eff := config.DefaultEffectiveConfig()
	eff.AccessorsChain = true
	eff.LogFieldName = "auditLog"
	eff.Sources = []string{"lombok.config"}

	javaSrc := `package com.acme;

import lombok.Data;
import lombok.Setter;
import lombok.extern.slf4j.Slf4j;

@Slf4j
@Setter
@Data
public class Account {
    private String id;
}
`
	// Hover @Slf4j
	hSlf4j := Provide(pluginapi.HoverProviderRequest{
		Path:       "Account.java",
		LanguageID: "java",
		Line:       6,
		Column:     2,
		Text:       javaSrc,
	}, eff, true)
	if !hSlf4j.Handled || !strings.Contains(hSlf4j.Markdown, "auditLog") || !strings.Contains(hSlf4j.Markdown, "lombok.config") {
		t.Fatalf("unexpected @Slf4j hover: %+v", hSlf4j)
	}

	// Hover @Setter
	hSetter := Provide(pluginapi.HoverProviderRequest{
		Path:       "Account.java",
		LanguageID: "java",
		Line:       7,
		Column:     2,
		Text:       javaSrc,
	}, eff, true)
	if !hSetter.Handled || !strings.Contains(hSetter.Markdown, "lombok.accessors.chain = true") {
		t.Fatalf("unexpected @Setter hover: %+v", hSetter)
	}

	// Hover lombok.config disabled vs enabled
	hCfgDisabled := Provide(pluginapi.HoverProviderRequest{
		Path:   "lombok.config",
		Line:   0,
		Column: 5,
		Text:   "config.stopBubbling = true",
	}, eff, false)
	if hCfgDisabled.Handled {
		t.Fatalf("expected config hover suppressed when enableConfig=false")
	}

	hCfgEnabled := Provide(pluginapi.HoverProviderRequest{
		Path:   "lombok.config",
		Line:   0,
		Column: 5,
		Text:   "config.stopBubbling = true",
	}, eff, true)
	if !hCfgEnabled.Handled || !strings.Contains(hCfgEnabled.Markdown, "config.stopBubbling") {
		t.Fatalf("unexpected config hover: %+v", hCfgEnabled)
	}
}
