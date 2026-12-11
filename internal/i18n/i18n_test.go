package i18n

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
)

func TestNormalizeAndResolveLocale(t *testing.T) {
	cases := []struct {
		input string
		want  Locale
		ok    bool
	}{
		{"en", LocaleEN, true},
		{"en-US", LocaleEN, true},
		{"en_GB.UTF-8", LocaleEN, true},
		{"zh", LocaleZhCN, true},
		{"zh-CN", LocaleZhCN, true},
		{"zh_CN.UTF-8", LocaleZhCN, true},
		{"zh-Hans-CN", LocaleZhCN, true},
		{"zh-TW", LocaleZhCN, true},
		{"ja-JP", "", false},
		{"fr-FR", "", false},
		{"C.UTF-8", "", false},
		{"POSIX", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeLocale(tc.input)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeLocale(%q) = (%q, %v), want (%q, %v)", tc.input, got, ok, tc.want, tc.ok)
		}
	}

	if got := ResolveLocale("ja-JP", "de-DE"); got != LocaleEN {
		t.Fatalf("unsupported locales must fall back to en, got %q", got)
	}
	if got := ResolveLocale("fr-FR", "zh_CN.UTF-8"); got != LocaleZhCN {
		t.Fatalf("expected second candidate zh-CN, got %q", got)
	}
}

func TestAcceptLanguageParsing(t *testing.T) {
	if got := ParseAcceptLanguage("fr-CH, fr;q=0.9, zh-CN;q=0.8, en;q=0.7"); got != LocaleZhCN {
		t.Fatalf("expected zh-CN, got %q", got)
	}
	if got := ParseAcceptLanguage("zh-CN;q=0, en-US;q=0.5"); got != LocaleEN {
		t.Fatalf("expected en when zh-CN has q=0, got %q", got)
	}
	if got := ParseAcceptLanguage("ja-JP, ko-KR;q=0.9"); got != LocaleEN {
		t.Fatalf("expected fallback to en for unsupported languages, got %q", got)
	}
	if _, ok := MatchAcceptLanguage("ja-JP, de-DE"); ok {
		t.Fatalf("expected MatchAcceptLanguage to return false for unsupported languages")
	}
}

func TestContextAndTranslation(t *testing.T) {
	if got := FromContext(context.Background()); got != LocaleEN {
		t.Fatalf("expected default en from empty context, got %q", got)
	}
	if got := FromContext(context.Background(), LocaleZhCN); got != LocaleZhCN {
		t.Fatalf("expected fallback zh-CN, got %q", got)
	}
	ctx := WithLocale(context.Background(), LocaleZhCN)
	if got := FromContext(ctx, LocaleEN); got != LocaleZhCN {
		t.Fatalf("expected context locale zh-CN to override fallback, got %q", got)
	}

	enMsg := T(context.Background(), "guard.read_only", "INSERT")
	if !strings.Contains(enMsg, "INSERT") || !strings.Contains(enMsg, "Read-only") {
		t.Fatalf("unexpected en message: %q", enMsg)
	}
	zhMsg := T(ctx, "guard.read_only", "INSERT")
	if !strings.Contains(zhMsg, "INSERT") || !strings.Contains(zhMsg, "只读") {
		t.Fatalf("unexpected zh-CN message: %q", zhMsg)
	}
}

var fmtVerbRe = regexp.MustCompile(`%(?:\[\d+\])?[-+# 0]*\*?(?:\d+|\*)?(?:\.(?:\d+|\*))?[vTtbcdoqxXUeEfFgGsp]`)

func extractFormatVerbs(s string) []string {
	cleaned := strings.ReplaceAll(s, "%%", "")
	return fmtVerbRe.FindAllString(cleaned, -1)
}

func TestCatalogKeyAndFormatParity(t *testing.T) {
	en := Catalog(LocaleEN)
	zh := Catalog(LocaleZhCN)

	if len(en) == 0 {
		t.Fatal("en catalog is empty")
	}

	var keys []string
	for k := range en {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		zhVal, ok := zh[k]
		if !ok {
			t.Errorf("missing key %q in zh-CN.json", k)
			continue
		}
		if strings.TrimSpace(en[k]) == "" {
			t.Errorf("empty value for key %q in en", k)
		}
		if strings.TrimSpace(zhVal) == "" {
			t.Errorf("empty value for key %q in zh-CN", k)
		}
		if strings.Contains(en[k], "%w") || strings.Contains(zhVal, "%w") {
			t.Errorf("invalid %%w format verb in i18n template %q (use %%v or wrap in caller)", k)
		}
		for _, r := range en[k] {
			if unicode.Is(unicode.Han, r) {
				t.Errorf("unexpected CJK character %q in English template %q (%q)", r, k, en[k])
				break
			}
		}
		enVerbs := extractFormatVerbs(en[k])
		zhVerbs := extractFormatVerbs(zhVal)
		if len(enVerbs) != len(zhVerbs) {
			t.Errorf("format verb count mismatch for %q: en=%v zh-CN=%v", k, enVerbs, zhVerbs)
			continue
		}
		for i := range enVerbs {
			if enVerbs[i] != zhVerbs[i] {
				t.Errorf("format verb[%d] mismatch for %q: en=%q zh-CN=%q", i, k, enVerbs[i], zhVerbs[i])
			}
		}
	}
	for k := range zh {
		if _, ok := en[k]; !ok {
			t.Errorf("extra key %q in zh-CN.json not present in en.json", k)
		}
	}
}
