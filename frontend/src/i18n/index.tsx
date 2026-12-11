import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { isWailsRuntime, setClientLocale, setClientTranslator, syncBackendLocale } from '../api/client';
import {
  getLocale,
  getPreference,
  getSystemLocale,
  getT,
  isOsLocaleHydrated,
  recomputeLocale,
  setLocalePreference,
  setOsLocaleFallback,
  subscribeLocale,
  translate,
  type I18nKey,
  type Locale,
  type LocalePreference,
  type Params,
  type TranslateFn,
} from './runtime.ts';

export { getLocale, getPreference, getSystemLocale, getT, setLocalePreference, setOsLocaleFallback, translate };
export type { I18nKey, Locale, LocalePreference, Params, TranslateFn };

function applyBrowserAndBackendSideEffects(locale: Locale) {
  if (typeof document !== 'undefined') {
    document.documentElement.lang = locale;
    document.title = translate(locale, 'shell.windowTitle');
  }
  setClientLocale(locale);
  setClientTranslator((key, params) => translate(locale, key as I18nKey, params));
  if (!isWailsRuntime() || getPreference() !== 'system' || isOsLocaleHydrated()) {
    void syncBackendLocale(locale);
  }
}

applyBrowserAndBackendSideEffects(getLocale());

interface I18nContextValue {
  locale: Locale;
  systemLocale: Locale;
  preference: LocalePreference;
  setPreference: (pref: LocalePreference) => void;
  t: TranslateFn;
}

const I18nContext = createContext<I18nContextValue | null>(null);

export function I18nProvider({ children }: { children: ReactNode }) {
  const [, setTick] = useState(0);

  useEffect(() => {
    const unsubscribe = subscribeLocale((loc) => {
      applyBrowserAndBackendSideEffects(loc);
      setTick((x) => x + 1);
    });
    const onLangChange = () => recomputeLocale();
    window.addEventListener('languagechange', onLangChange);
    applyBrowserAndBackendSideEffects(getLocale());
    return () => {
      unsubscribe();
      window.removeEventListener('languagechange', onLangChange);
    };
  }, []);

  const setPreference = useCallback((pref: LocalePreference) => {
    setLocalePreference(pref);
  }, []);

  const systemLocale = getSystemLocale();
  const locale = getLocale();
  const preference = getPreference();

  const t = useCallback<TranslateFn>((key, params) => translate(locale, key, params), [locale]);

  const value = useMemo<I18nContextValue>(
    () => ({ locale, systemLocale, preference, setPreference, t }),
    [locale, systemLocale, preference, setPreference, t]
  );

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>;
}

export function useI18n(): I18nContextValue {
  const ctx = useContext(I18nContext);
  if (ctx) return ctx;
  const locale = getLocale();
  return {
    locale,
    systemLocale: getSystemLocale(),
    preference: getPreference(),
    setPreference: setLocalePreference,
    t: (key, params) => translate(locale, key, params),
  };
}
