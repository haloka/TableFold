import type { Locale, LocalePreference } from './types.ts';

export const LOCALE_STORAGE_KEY = 'tf.locale';

/**
 * Normalizes a BCP 47 or POSIX locale tag to a supported Locale, or null if unsupported.
 */
export function normalizeLocaleTag(tag?: string | null): Locale | null {
  if (!tag) return null;
  let s = tag.trim();
  if (!s) return null;
  const dotOrAt = s.search(/[.@]/);
  if (dotOrAt >= 0) s = s.slice(0, dotOrAt);
  s = s.replace(/_/g, '-').toLowerCase();
  if (!s || s === 'c' || s === 'posix') return null;
  if (s === 'zh' || s.startsWith('zh-')) return 'zh-CN';
  if (s === 'en' || s.startsWith('en-')) return 'en';
  return null;
}

/**
 * Resolves the OS/browser system language, falling back to 'en' when unsupported or unavailable.
 */
export function resolveSystemLocale(osLocaleFallback?: string | null, preferOsLocale = false): Locale {
  const candidates: string[] = [];
  if (preferOsLocale && osLocaleFallback) {
    candidates.push(osLocaleFallback);
  }
  if (typeof navigator !== 'undefined') {
    if (Array.isArray(navigator.languages)) {
      for (const lang of navigator.languages) {
        if (lang) candidates.push(lang);
      }
    }
    if (navigator.language) candidates.push(navigator.language);
  }
  if (!preferOsLocale && osLocaleFallback) {
    candidates.push(osLocaleFallback);
  }

  for (const cand of candidates) {
    const norm = normalizeLocaleTag(cand);
    if (norm) return norm;
  }
  return 'en';
}

export function resolveEffectiveLocale(
  pref: LocalePreference,
  osLocaleFallback?: string | null,
  preferOsLocale = false
): Locale {
  if (pref === 'en' || pref === 'zh-CN') return pref;
  return resolveSystemLocale(osLocaleFallback, preferOsLocale);
}

export function loadLocalePreference(): LocalePreference {
  try {
    const raw = localStorage.getItem(LOCALE_STORAGE_KEY);
    if (!raw) return 'system';
    const parsed = JSON.parse(raw);
    if (parsed === 'system' || parsed === 'en' || parsed === 'zh-CN') {
      return parsed;
    }
  } catch {
    // Ignore storage read or malformed JSON errors
  }
  return 'system';
}

export function saveLocalePreference(pref: LocalePreference): void {
  try {
    localStorage.setItem(LOCALE_STORAGE_KEY, JSON.stringify(pref));
  } catch {
    // Storage unavailable
  }
}
