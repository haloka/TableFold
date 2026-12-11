//go:build windows

package i18n

import (
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL                = windows.NewLazySystemDLL("kernel32.dll")
	procGetUserDefaultLocaleNm = kernel32DLL.NewProc("GetUserDefaultLocaleName")
)

func envLocaleCandidate() string {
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

// RawOSLocale returns the host OS locale tag from environment overrides or Windows user locale.
func RawOSLocale() string {
	if env := envLocaleCandidate(); env != "" {
		return env
	}
	if procGetUserDefaultLocaleNm.Find() != nil {
		return ""
	}
	// LOCALE_NAME_MAX_LENGTH is 85 UTF-16 code units including terminating NUL.
	var buf [85]uint16
	ret, _, _ := procGetUserDefaultLocaleNm.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if ret == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf[:]))
}

// DetectOSLocale resolves the host OS locale to a supported Locale, defaulting to LocaleEN.
func DetectOSLocale() Locale {
	return ResolveLocale(RawOSLocale())
}
