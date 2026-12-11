import { en, type EnMessages } from './locales/en/index.ts';
import { zhCN } from './locales/zh-CN/index.ts';
import { loadLocalePreference, resolveEffectiveLocale, resolveSystemLocale, saveLocalePreference } from './resolve.ts';
import type { Locale, LocalePreference, Params } from './types.ts';

export type { Locale, LocalePreference, Params } from './types.ts';

export type I18nKey = {
  [N in keyof EnMessages]: `${N & string}.${Extract<keyof EnMessages[N], string>}`;
}[keyof EnMessages];

export type TranslateFn = (key: I18nKey, params?: Params) => string;

const CATALOGS: Record<Locale, Record<string, Record<string, string>>> = {
  en,
  'zh-CN': zhCN,
};

function interpolate(template: string, params?: Params): string {
  if (!params) return template;
  return template.replace(/\{([A-Za-z0-9_]+)\}/g, (match, name) => {
    const v = params[name];
    return v === undefined || v === null ? match : String(v);
  });
}

export function translate(locale: Locale, key: I18nKey, params?: Params): string {
  const dot = key.indexOf('.');
  const ns = key.slice(0, dot);
  const k = key.slice(dot + 1);
  const msg = CATALOGS[locale]?.[ns]?.[k] ?? CATALOGS.en[ns]?.[k] ?? key;
  return interpolate(msg, params);
}

let currentPreference: LocalePreference = loadLocalePreference();
let currentOsFallback: string | null = null;
let currentPreferOsLocale = false;
let osLocaleHydrated = false;
let currentLocale: Locale = resolveEffectiveLocale(currentPreference, currentOsFallback, currentPreferOsLocale);
const listeners = new Set<(locale: Locale) => void>();

function notifyListeners() {
  for (const fn of listeners) {
    fn(currentLocale);
  }
}

export function recomputeLocale(): void {
  const next = resolveEffectiveLocale(currentPreference, currentOsFallback, currentPreferOsLocale);
  const changed = next !== currentLocale;
  currentLocale = next;
  if (changed || listeners.size > 0) {
    notifyListeners();
  }
}

export function getLocale(): Locale {
  return currentLocale;
}

export function getSystemLocale(): Locale {
  return resolveSystemLocale(currentOsFallback, currentPreferOsLocale);
}

export function getPreference(): LocalePreference {
  return currentPreference;
}

export function isOsLocaleHydrated(): boolean {
  return osLocaleHydrated;
}

export function getT(): TranslateFn {
  const loc = currentLocale;
  return (key, params) => translate(loc, key, params);
}

export function setOsLocaleFallback(osLocale?: string | null, preferOsLocale = false): void {
  const nextFallback = osLocale ?? null;
  if (osLocaleHydrated && nextFallback === currentOsFallback && preferOsLocale === currentPreferOsLocale) {
    return;
  }
  osLocaleHydrated = true;
  currentOsFallback = nextFallback;
  currentPreferOsLocale = preferOsLocale;
  recomputeLocale();
}

export function setLocalePreference(pref: LocalePreference): void {
  currentPreference = pref;
  saveLocalePreference(pref);
  recomputeLocale();
}

export function subscribeLocale(listener: (locale: Locale) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
