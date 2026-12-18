package vim

import "testing"

func TestNormalizeAndCloneSettings(t *testing.T) {
	input := Settings{
		Enabled: true,
		Handlers: map[string]Handler{
			"CTRL+A": HandlerIDE,
			"Escape": HandlerVim,
			"Ctrl+Z": HandlerIDE,
			"Ctrl+B": "other",
		},
	}

	normalized := NormalizeSettings(input)
	if !normalized.Enabled || len(normalized.Handlers) != 2 {
		t.Fatalf("normalized settings = %#v", normalized)
	}
	if HandlerFor(normalized, "ctrl+a") != HandlerIDE || HandlerFor(normalized, "Escape") != HandlerVim {
		t.Fatalf("normalized handlers = %#v", normalized.Handlers)
	}
	if HandlerFor(normalized, "Ctrl+Z") != "" {
		t.Fatalf("unsupported shortcut has a handler: %#v", normalized.Handlers)
	}

	cloned := CloneSettings(input)
	if !EqualSettings(cloned, normalized) {
		t.Fatalf("cloned settings = %#v, want %#v", cloned, normalized)
	}
	cloned.Handlers["ctrl+a"] = HandlerVim
	if HandlerFor(normalized, "Ctrl+A") != HandlerIDE {
		t.Fatal("cloning settings reused the original handler map")
	}
}

func TestConflictDefaultsAndHandlerOverrides(t *testing.T) {
	settings := DefaultSettings()
	if got := HandlerFor(settings, "Escape"); got != HandlerIDE {
		t.Fatalf("Escape default handler = %q, want %q", got, HandlerIDE)
	}
	if got := HandlerFor(settings, "Ctrl+A"); got != HandlerVim {
		t.Fatalf("Ctrl+A default handler = %q, want %q", got, HandlerVim)
	}
	for _, stroke := range []string{"Ctrl+X", "Ctrl+Y"} {
		if got := HandlerFor(settings, stroke); got != HandlerVim {
			t.Errorf("%s default handler = %q, want %q", stroke, got, HandlerVim)
		}
	}

	settings.Handlers["CTRL+A"] = HandlerIDE
	if got := HandlerFor(settings, "ctrl+a"); got != HandlerIDE {
		t.Fatalf("overridden Ctrl+A handler = %q, want %q", got, HandlerIDE)
	}
}
