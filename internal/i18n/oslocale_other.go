//go:build !windows

package i18n

import (
	"os"
	"strings"
)

// RawOSLocale returns the host OS locale tag from standard locale environment variables.
func RawOSLocale() string {
	for _, k := range []string{"TABLEFOLD_LOCALE", "LC_ALL", "LC_MESSAGES", "LANG"} {
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			continue
		}
		base := strings.ToUpper(strings.SplitN(strings.SplitN(v, ".", 2)[0], "@", 2)[0])
		if base == "C" || base == "POSIX" {
			continue
		}
		return v
	}
	return ""
}

// DetectOSLocale resolves the host OS locale to a supported Locale, defaulting to LocaleEN.
func DetectOSLocale() Locale {
	return ResolveLocale(RawOSLocale())
}
