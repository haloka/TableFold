import assert from 'node:assert/strict';
import test from 'node:test';
import {
  normalizeLocaleTag,
  resolveEffectiveLocale,
  resolveSystemLocale,
} from '../src/i18n/resolve.ts';
import { getLocale, isOsLocaleHydrated, setLocalePreference, setOsLocaleFallback } from '../src/i18n/runtime.ts';
import { formatCount } from '../src/demo/catalog.ts';
import { computeRoutingChanges, formatBindingLiteral } from '../src/lib/sql.ts';
import { en } from '../src/i18n/locales/en/index.ts';
import { zhCN } from '../src/i18n/locales/zh-CN/index.ts';

function withMockNavigator(
  value: { languages?: readonly string[]; language?: string } | undefined,
  fn: () => void,
) {
  const desc = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value,
  });
  try {
    fn();
  } finally {
    if (desc) {
      Object.defineProperty(globalThis, 'navigator', desc);
    } else {
      delete (globalThis as Record<string, unknown>).navigator;
    }
  }
}

test('locale resolution normalizes BCP 47 / POSIX tags and falls back to English', () => {
  assert.equal(normalizeLocaleTag('zh-CN'), 'zh-CN');
  assert.equal(normalizeLocaleTag('zh_Hans_CN.UTF-8'), 'zh-CN');
  assert.equal(normalizeLocaleTag('en-US'), 'en');
  assert.equal(normalizeLocaleTag('ja-JP'), null);
  assert.equal(normalizeLocaleTag(''), null);

  withMockNavigator({ languages: ['ja-JP'], language: 'ja-JP' }, () => {
    assert.equal(resolveSystemLocale('zh-CN'), 'zh-CN');
    assert.equal(resolveSystemLocale('en-US'), 'en');
    assert.equal(resolveSystemLocale('fr-FR'), 'en');
    assert.equal(resolveSystemLocale(''), 'en');

    assert.equal(resolveEffectiveLocale('system', 'zh-CN'), 'zh-CN');
    assert.equal(resolveEffectiveLocale('system', 'fr-FR'), 'en');
    assert.equal(resolveEffectiveLocale('en', 'zh-CN'), 'en');
    assert.equal(resolveEffectiveLocale('zh-CN', 'en-US'), 'zh-CN');
  });

  withMockNavigator({ languages: ['fr-FR', 'zh-TW'], language: 'fr-FR' }, () => {
    assert.equal(resolveSystemLocale('en-US'), 'zh-CN');
  });

  // Desktop mode prefers OS locale over embedded WebView navigator.language (e.g. Linux WebKitGTK defaults to en-US).
  withMockNavigator({ languages: ['en-US'], language: 'en-US' }, () => {
    assert.equal(resolveSystemLocale('zh_CN.UTF-8', false), 'en');
    assert.equal(resolveSystemLocale('zh_CN.UTF-8', true), 'zh-CN');
    assert.equal(resolveEffectiveLocale('system', 'zh_CN.UTF-8', true), 'zh-CN');
    assert.equal(resolveEffectiveLocale('en', 'zh_CN.UTF-8', true), 'en');
  });
});

test('setOsLocaleFallback tracks hydration and respects desktop preference', () => {
  const prev = getLocale();
  try {
    setLocalePreference('system');
    withMockNavigator({ languages: ['en-US'], language: 'en-US' }, () => {
      setOsLocaleFallback('zh_CN.UTF-8', true);
      assert.equal(isOsLocaleHydrated(), true);
      assert.equal(getLocale(), 'zh-CN');

      setOsLocaleFallback('zh_CN.UTF-8', false);
      assert.equal(getLocale(), 'en');
    });
  } finally {
    setOsLocaleFallback(null, false);
    setLocalePreference(prev);
  }
});

test('runtime locale switches formatCount and routing placeholder comments cleanly', () => {
  const prev = getLocale();
  try {
    setLocalePreference('en');
    assert.equal(getLocale(), 'en');
    assert.equal(formatCount(25_000), '25K');
    assert.equal(formatCount(2_500_000_000), '2.5B');

    const enPlaceholder = formatBindingLiteral('', {
      param: 'channel_id',
      column: 'channel_id',
      quote: "'",
      operator: '=',
      hasCondition: false,
      valueStart: 0,
      valueEnd: 0,
    });
    assert.equal(enPlaceholder, '/* fill channel_id */');

    setLocalePreference('zh-CN');
    assert.equal(getLocale(), 'zh-CN');
    assert.equal(formatCount(25_000), '2.5 万');
    assert.equal(formatCount(2_500_000_000), '25.0 亿');

    const zhPlaceholder = formatBindingLiteral('', {
      param: 'channel_id',
      column: 'channel_id',
      quote: "'",
      operator: '=',
      hasCondition: false,
      valueStart: 0,
      valueEnd: 0,
    });
    assert.equal(zhPlaceholder, '/* 填 channel_id */');
  } finally {
    setLocalePreference(prev);
  }
});

test('computeRoutingChanges updates both English and Chinese routing placeholder comments', () => {
  const prev = getLocale();
  try {
    setLocalePreference('en');
    const enSql = 'SELECT * FROM orders WHERE user_id = /* fill user_id */ 0';
    const enChanges = computeRoutingChanges(
      enSql,
      0,
      ['user_id'],
      { user_id: '42' },
      [
        {
          param: 'user_id',
          column: 'user_id',
          quote: '',
          operator: '=',
          hasCondition: true,
          valueStart: enSql.indexOf('/*'),
          valueEnd: enSql.length,
        },
      ],
      'user_id',
    );
    assert.equal(enChanges.length > 0, true);

    const zhSql = 'SELECT * FROM orders WHERE user_id = /* 填 user_id */ 0';
    const zhChanges = computeRoutingChanges(
      zhSql,
      0,
      ['user_id'],
      { user_id: '42' },
      [
        {
          param: 'user_id',
          column: 'user_id',
          quote: '',
          operator: '=',
          hasCondition: true,
          valueStart: zhSql.indexOf('/*'),
          valueEnd: zhSql.length,
        },
      ],
      'user_id',
    );
    assert.equal(zhChanges.length > 0, true);
  } finally {
    setLocalePreference(prev);
  }
});

test('all en and zh-CN i18n namespaces and leaf keys match 1:1 with non-empty strings', () => {
  const enNamespaces = Object.keys(en).sort();
  const zhNamespaces = Object.keys(zhCN).sort();
  assert.deepEqual(zhNamespaces, enNamespaces);

  for (const ns of enNamespaces) {
    const enSlice = en[ns as keyof typeof en] as Record<string, string>;
    const zhSlice = zhCN[ns as keyof typeof zhCN] as Record<string, string>;
    const enKeys = Object.keys(enSlice).sort();
    const zhKeys = Object.keys(zhSlice).sort();
    assert.deepEqual(zhKeys, enKeys, `Key mismatch in namespace "${ns}"`);

    for (const k of enKeys) {
      assert.equal(typeof enSlice[k], 'string', `Non-string value at en.${ns}.${k}`);
      assert.equal(enSlice[k].trim().length > 0, true, `Empty string at en.${ns}.${k}`);
      assert.equal(typeof zhSlice[k], 'string', `Non-string value at zh-CN.${ns}.${k}`);
      assert.equal(zhSlice[k].trim().length > 0, true, `Empty string at zh-CN.${ns}.${k}`);
    }
  }
});
