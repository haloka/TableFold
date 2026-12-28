import { useEffect } from 'react';
import { Icon } from './Icon';
import { useI18n } from '../i18n';

export type UiDensity = 'compact' | 'comfortable';

const ZOOM_STEPS = [80, 90, 100, 110, 115, 125, 135, 150] as const;

interface PreferencesDrawerProps {
  theme: 'dark' | 'light';
  density: UiDensity;
  uiZoom: number;
  sidebarVisible: boolean;
  onTheme: (t: 'dark' | 'light') => void;
  onDensity: (d: UiDensity) => void;
  onSetZoom?: (pct: number) => void;
  onToggleSidebar: (show: boolean) => void;
  onResetDefaults: () => void;
  onClose: () => void;
}

export function PreferencesDrawer({
  theme,
  density,
  uiZoom,
  sidebarVisible,
  onTheme,
  onDensity,
  onSetZoom,
  onToggleSidebar,
  onResetDefaults,
  onClose,
}: PreferencesDrawerProps) {
  const { preference, setPreference, t } = useI18n();

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        onClose();
      }
    };
    window.addEventListener('keydown', onKey, true);
    return () => window.removeEventListener('keydown', onKey, true);
  }, [onClose]);

  const stepZoom = (dir: 1 | -1) => {
    if (!onSetZoom) return;
    if (dir > 0) {
      const next = ZOOM_STEPS.find((z) => z > uiZoom) ?? ZOOM_STEPS[ZOOM_STEPS.length - 1];
      onSetZoom(next);
    } else {
      for (let i = ZOOM_STEPS.length - 1; i >= 0; i--) {
        if (ZOOM_STEPS[i] < uiZoom) {
          onSetZoom(ZOOM_STEPS[i]);
          return;
        }
      }
      onSetZoom(ZOOM_STEPS[0]);
    }
  };

  return (
    <div
      className="drawer-scrim"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <aside className="prefs-drawer" role="dialog" aria-modal="true" aria-label={t('shell.prefsDialogAria')}>
        <header className="prefs-head">
          <div className="prefs-head-text">
            <h2>{t('shell.prefsTitle')}</h2>
            <p>{t('shell.prefsSubtitle')}</p>
          </div>
          <button type="button" className="icon-btn" aria-label={t('common.close')} onClick={onClose}>
            <Icon name="x" size={16} />
          </button>
        </header>

        <div className="prefs-body">
          <section className="prefs-section">
            <div className="prefs-label">{t('shell.prefsSectionAppearance')}</div>
            <div className="prefs-seg" role="radiogroup" aria-label={t('shell.prefsSectionAppearance')}>
              <button
                type="button"
                role="radio"
                aria-checked={theme === 'dark'}
                className={theme === 'dark' ? 'active' : ''}
                onClick={() => onTheme('dark')}
              >
                <Icon name="moon" size={14} />
                {t('shell.prefsThemeDark')}
              </button>
              <button
                type="button"
                role="radio"
                aria-checked={theme === 'light'}
                className={theme === 'light' ? 'active' : ''}
                onClick={() => onTheme('light')}
              >
                <Icon name="sun" size={14} />
                {t('shell.prefsThemeLight')}
              </button>
            </div>
          </section>

          <section className="prefs-section">
            <div className="prefs-label">{t('shell.prefsSectionDensity')}</div>
            <div className="prefs-seg" role="radiogroup" aria-label={t('shell.prefsSectionDensity')}>
              <button
                type="button"
                role="radio"
                aria-checked={density === 'compact'}
                className={density === 'compact' ? 'active' : ''}
                onClick={() => onDensity('compact')}
              >
                {t('shell.prefsDensityCompact')}
              </button>
              <button
                type="button"
                role="radio"
                aria-checked={density === 'comfortable'}
                className={density === 'comfortable' ? 'active' : ''}
                onClick={() => onDensity('comfortable')}
              >
                {t('shell.prefsDensityComfortable')}
              </button>
            </div>
          </section>

          <section className="prefs-section">
            <div className="prefs-label">{t('shell.prefsSectionLanguage')}</div>
            <div className="prefs-seg cols-3" role="radiogroup" aria-label={t('shell.prefsSectionLanguage')}>
              <button
                type="button"
                role="radio"
                aria-checked={preference === 'system'}
                className={preference === 'system' ? 'active' : ''}
                onClick={() => setPreference('system')}
              >
                {t('shell.prefsLangSystem')}
              </button>
              <button
                type="button"
                role="radio"
                aria-checked={preference === 'zh-CN'}
                className={preference === 'zh-CN' ? 'active' : ''}
                onClick={() => setPreference('zh-CN')}
              >
                {t('common.langZhCN')}
              </button>
              <button
                type="button"
                role="radio"
                aria-checked={preference === 'en'}
                className={preference === 'en' ? 'active' : ''}
                onClick={() => setPreference('en')}
              >
                {t('common.langEnglish')}
              </button>
            </div>
          </section>

          <section className="prefs-section">
            <div className="prefs-label">
              <span>{t('shell.prefsSectionZoom')}</span>
              <span className="mono muted">{uiZoom}%</span>
            </div>
            {onSetZoom ? (
              <>
                <div className="prefs-zoom-controls">
                  <button
                    type="button"
                    className="btn sm"
                    disabled={uiZoom <= ZOOM_STEPS[0]}
                    onClick={() => stepZoom(-1)}
                    aria-label={t('shell.zoomOutItem')}
                  >
                    −
                  </button>
                  <button
                    type="button"
                    className="btn sm"
                    disabled={uiZoom === 100}
                    onClick={() => onSetZoom(100)}
                  >
                    100%
                  </button>
                  <button
                    type="button"
                    className="btn sm"
                    disabled={uiZoom >= ZOOM_STEPS[ZOOM_STEPS.length - 1]}
                    onClick={() => stepZoom(1)}
                    aria-label={t('shell.zoomInItem')}
                  >
                    +
                  </button>
                </div>
                <div className="prefs-zoom-pills">
                  {[80, 90, 100, 110, 125, 135, 150].map((pct) => (
                    <button
                      key={pct}
                      type="button"
                      className={`prefs-pill mono${uiZoom === pct ? ' active' : ''}`}
                      onClick={() => onSetZoom(pct)}
                    >
                      {pct}%
                    </button>
                  ))}
                </div>
              </>
            ) : (
              <p className="prefs-note">{t('shell.prefsZoomDesktopOnly')}</p>
            )}
          </section>

          <section className="prefs-section">
            <div className="prefs-label">{t('shell.prefsSectionWorkspace')}</div>
            <label className="prefs-toggle-row">
              <div className="prefs-toggle-text">
                <span>{t('shell.prefsShowSidebar')}</span>
                <small>{t('shell.prefsShowSidebarDesc')}</small>
              </div>
              <input
                type="checkbox"
                checked={sidebarVisible}
                onChange={(e) => onToggleSidebar(e.target.checked)}
              />
            </label>
            <div className="prefs-info-card">
              <div>{t('shell.prefsTypographyNote')}</div>
              <div className="muted">{t('shell.prefsKeymapNote')}</div>
            </div>
          </section>
        </div>

        <footer className="prefs-foot">
          <button type="button" className="btn ghost" onClick={onResetDefaults}>
            {t('shell.prefsResetBtn')}
          </button>
          <button type="button" className="btn primary" onClick={onClose}>
            {t('shell.prefsDoneBtn')}
          </button>
        </footer>
      </aside>
    </div>
  );
}
