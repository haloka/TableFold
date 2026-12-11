package i18n

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
)

// Locale identifies a supported UI/diagnostic language.
type Locale string

const (
	LocaleEN   Locale = "en"
	LocaleZhCN Locale = "zh-CN"
)

type ctxKey struct{}

//go:embed locales/*.json locales/*/*.json
var localeFS embed.FS

var catalogs = loadCatalogs()

func loadCatalogs() map[Locale]map[string]string {
	out := map[Locale]map[string]string{
		LocaleEN:   {},
		LocaleZhCN: {},
	}
	loadFile := func(loc Locale, path string) {
		raw, err := localeFS.ReadFile(path)
		if err != nil {
			panic(fmt.Sprintf("i18n: read %s: %v", path, err))
		}
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			panic(fmt.Sprintf("i18n: parse %s: %v", path, err))
		}
		for k, v := range m {
			if _, dup := out[loc][k]; dup {
				panic(fmt.Sprintf("i18n: duplicate key %q in %s", k, path))
			}
			out[loc][k] = v
		}
	}
	loadDir := func(loc Locale, base string) {
		loadFile(loc, "locales/"+base+".json")
		matches, err := fs.Glob(localeFS, "locales/"+base+"/*.json")
		if err != nil {
			panic(fmt.Sprintf("i18n: glob locales/%s/*.json: %v", base, err))
		}
		sort.Strings(matches)
		for _, p := range matches {
			loadFile(loc, p)
		}
	}
	loadDir(LocaleEN, "en")
	loadDir(LocaleZhCN, "zh-CN")
	return out
}

// NormalizeLocale maps a BCP 47 or POSIX locale tag to a supported Locale.
// Unsupported tags return ("", false).
func NormalizeLocale(tag string) (Locale, bool) {
	s := strings.TrimSpace(tag)
	if s == "" {
		return "", false
	}
	if idx := strings.IndexAny(s, ".@"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "_", "-"))
	if s == "" || s == "c" || s == "posix" {
		return "", false
	}
	if s == "zh" || strings.HasPrefix(s, "zh-") {
		return LocaleZhCN, true
	}
	if s == "en" || strings.HasPrefix(s, "en-") {
		return LocaleEN, true
	}
	return "", false
}

// ResolveLocale returns the first supported Locale from candidates, falling back to LocaleEN.
func ResolveLocale(candidates ...string) Locale {
	for _, c := range candidates {
		if loc, ok := NormalizeLocale(c); ok {
			return loc
		}
	}
	return LocaleEN
}

// MatchAcceptLanguage parses an HTTP Accept-Language header by q-weight and returns
// the highest-priority supported Locale, if any.
func MatchAcceptLanguage(header string) (Locale, bool) {
	type langPref struct {
		tag   string
		q     float64
		order int
	}
	parts := strings.Split(header, ",")
	prefs := make([]langPref, 0, len(parts))
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segments := strings.Split(part, ";")
		tag := strings.TrimSpace(segments[0])
		if tag == "" || tag == "*" {
			continue
		}
		q := 1.0
		skip := false
		for _, param := range segments[1:] {
			param = strings.TrimSpace(param)
			if strings.HasPrefix(strings.ToLower(param), "q=") {
				val, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64)
				if err != nil || val <= 0 || val > 1 {
					skip = true
					break
				}
				q = val
			}
		}
		if skip {
			continue
		}
		prefs = append(prefs, langPref{tag: tag, q: q, order: i})
	}
	sort.SliceStable(prefs, func(i, j int) bool {
		if prefs[i].q != prefs[j].q {
			return prefs[i].q > prefs[j].q
		}
		return prefs[i].order < prefs[j].order
	})
	for _, p := range prefs {
		if loc, ok := NormalizeLocale(p.tag); ok {
			return loc, true
		}
	}
	return "", false
}

// ParseAcceptLanguage returns the matched Locale from an Accept-Language header or LocaleEN.
func ParseAcceptLanguage(header string) Locale {
	if loc, ok := MatchAcceptLanguage(header); ok {
		return loc
	}
	return LocaleEN
}

// WithLocale returns a derived context carrying loc (normalized, defaulting to LocaleEN).
func WithLocale(ctx context.Context, loc Locale) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized := ResolveLocale(string(loc))
	return context.WithValue(ctx, ctxKey{}, normalized)
}

// FromContext extracts the Locale from ctx, checking optional fallbacks before LocaleEN.
func FromContext(ctx context.Context, fallbacks ...Locale) Locale {
	if ctx != nil {
		if loc, ok := ctx.Value(ctxKey{}).(Locale); ok {
			if norm, valid := NormalizeLocale(string(loc)); valid {
				return norm
			}
		}
	}
	for _, fb := range fallbacks {
		if norm, valid := NormalizeLocale(string(fb)); valid {
			return norm
		}
	}
	return LocaleEN
}

// TLocale translates key in loc, falling back to LocaleEN and then the key itself.
func TLocale(loc Locale, key string, args ...any) string {
	norm := ResolveLocale(string(loc))
	tmpl, ok := catalogs[norm][key]
	if !ok {
		tmpl, ok = catalogs[LocaleEN][key]
	}
	if !ok {
		return key
	}
	if len(args) > 0 {
		return fmt.Sprintf(tmpl, args...)
	}
	return tmpl
}

// T translates key using the Locale stored on ctx, defaulting to LocaleEN.
func T(ctx context.Context, key string, args ...any) string {
	return TLocale(FromContext(ctx), key, args...)
}

// Catalog returns a shallow copy of the message map for loc (or LocaleEN).
func Catalog(loc Locale) map[string]string {
	norm := ResolveLocale(string(loc))
	src := catalogs[norm]
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
