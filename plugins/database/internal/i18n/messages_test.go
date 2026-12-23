package i18n

import (
	"regexp"
	"strings"
	"testing"
)

var fmtVerbRe = regexp.MustCompile(`%[+#0 -]*[0-9.*]*[vTtbcdoOqxXUeEfFgGsp%]`)

func TestCatalogKeyParityBetweenENAndZhHans(t *testing.T) {
	en := Catalog(LocaleEN)
	zh := Catalog(LocaleZhHans)

	if len(en) == 0 {
		t.Fatal("en catalog must not be empty")
	}

	for k, enVal := range en {
		if strings.TrimSpace(enVal) == "" {
			t.Errorf("en catalog has empty value for key %q", k)
		}
		zhVal, ok := zh[k]
		if !ok {
			t.Errorf("zh-Hans catalog missing key %q", k)
			continue
		}
		if strings.TrimSpace(zhVal) == "" {
			t.Errorf("zh-Hans catalog has empty value for key %q", k)
		}
		enVerbs := fmtVerbRe.FindAllString(enVal, -1)
		zhVerbs := fmtVerbRe.FindAllString(zhVal, -1)
		if len(enVerbs) != len(zhVerbs) {
			t.Errorf("format placeholder count mismatch for key %q: en=%v zh-Hans=%v", k, enVerbs, zhVerbs)
			continue
		}
		// P2-5: Compare placeholder verb types position-by-position.
		for idx := range enVerbs {
			if enVerbs[idx] != zhVerbs[idx] {
				t.Errorf("format placeholder mismatch for key %q at pos %d: en=%q zh-Hans=%q", k, idx, enVerbs[idx], zhVerbs[idx])
			}
		}
	}

	for k := range zh {
		if _, ok := en[k]; !ok {
			t.Errorf("zh-Hans catalog has extra key %q missing from en", k)
		}
	}

	if len(en) != len(zh) {
		t.Fatalf("catalog sizes differ: en=%d zh-Hans=%d", len(en), len(zh))
	}
}

func TestMessagesLocaleResolutionAndFormatting(t *testing.T) {
	enMsg := New("en-US")
	if enMsg.Locale() != LocaleEN {
		t.Fatalf("en locale = %q", enMsg.Locale())
	}
	if got := enMsg.T(KeyConsoleCompletedRows, 12, 34); got != "Fetched 12 row(s) in 34 ms" {
		t.Fatalf("en formatted = %q", got)
	}

	zhMsg := New("zh-CN")
	if zhMsg.Locale() != LocaleZhHans {
		t.Fatalf("zh locale = %q", zhMsg.Locale())
	}
	if got := zhMsg.T(KeyConsoleCompletedRows, 12, 34); got != "已获取 12 行，耗时 34 毫秒" {
		t.Fatalf("zh formatted = %q", got)
	}
}
