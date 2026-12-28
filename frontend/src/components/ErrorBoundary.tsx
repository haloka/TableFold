import { Component, type ErrorInfo, type ReactNode } from 'react';
import { getT } from '../i18n';

interface ErrorBoundaryProps {
  children: ReactNode;
  variant?: 'fullscreen' | 'panel';
  resetKey?: string;
  onCloseTab?: () => void;
}

interface State {
  error: Error | null;
  info: string;
}

export class ErrorBoundary extends Component<ErrorBoundaryProps, State> {
  state: State = { error: null, info: '' };

  static getDerivedStateFromError(error: Error): State {
    return { error, info: '' };
  }

  componentDidUpdate(prevProps: ErrorBoundaryProps) {
    if (this.state.error && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ error: null, info: '' });
    }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    this.setState({ error, info: info.componentStack ?? '' });
    // eslint-disable-next-line no-console
    console.error('[TableFold UI ErrorBoundary]', error, info);
  }

  render() {
    if (!this.state.error) return this.props.children;
    const t = getT();
    const isPanel = this.props.variant === 'panel';
    const msg = `${this.state.error.name}: ${this.state.error.message}\n${this.state.error.stack ?? ''}\n${this.state.info}`.trim();
    return (
      <div
        style={{
          height: isPanel ? '100%' : '100vh',
          flex: isPanel ? 1 : undefined,
          overflow: 'auto',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          background: 'var(--bg, #0e1116)',
          color: 'var(--text, #e6edf3)',
          padding: 24,
          fontFamily: "var(--sans, Inter, 'Segoe UI', 'Noto Sans SC', 'Microsoft YaHei', 'PingFang SC', system-ui, sans-serif)",
        }}
      >
        <div
          style={{
            maxWidth: 680,
            width: '100%',
            background: 'var(--panel, #161b22)',
            border: '1px solid var(--border, #30363d)',
            borderRadius: 10,
            padding: 20,
            display: 'flex',
            flexDirection: 'column',
            gap: 12,
          }}
        >
          <div style={{ fontSize: 16, fontWeight: 700, color: 'var(--danger, #f85149)' }}>{t('common.errorBoundaryTitle')}</div>
          <div style={{ fontSize: 13, color: 'var(--muted, #8b949e)', lineHeight: 1.5 }}>{t('common.errorBoundaryDesc')}</div>
          <pre
            style={{
              margin: 0,
              padding: 12,
              background: 'var(--bg, #0d1117)',
              border: '1px solid var(--border, #30363d)',
              borderRadius: 6,
              fontSize: 12,
              lineHeight: 1.45,
              maxHeight: 260,
              overflow: 'auto',
              whiteSpace: 'pre-wrap',
              wordBreak: 'break-word',
              fontFamily: "var(--mono, 'JetBrains Mono', 'Cascadia Mono', 'SF Mono', Menlo, Consolas, 'Liberation Mono', 'Noto Sans SC', 'Microsoft YaHei', 'PingFang SC', ui-monospace, monospace)",
              color: 'var(--danger, #ffa198)',
            }}
          >
            {msg}
          </pre>
          <div style={{ display: 'flex', gap: 8, justifyContent: 'flex-end', flexWrap: 'wrap' }}>
            <button
              type="button"
              onClick={() => navigator.clipboard?.writeText(msg)}
              style={{
                padding: '6px 12px',
                borderRadius: 6,
                border: '1px solid var(--border, #30363d)',
                background: 'var(--panel-2, #21262d)',
                color: 'var(--text, #e6edf3)',
                cursor: 'pointer',
              }}
            >
              {t('common.errorBoundaryCopy')}
            </button>
            {this.props.onCloseTab && (
              <button
                type="button"
                onClick={() => {
                  this.setState({ error: null, info: '' });
                  this.props.onCloseTab?.();
                }}
                style={{
                  padding: '6px 12px',
                  borderRadius: 6,
                  border: '1px solid var(--border, #30363d)',
                  background: 'var(--panel-2, #21262d)',
                  color: 'var(--text, #e6edf3)',
                  cursor: 'pointer',
                }}
              >
                {t('common.errorBoundaryCloseTab')}
              </button>
            )}
            <button
              type="button"
              onClick={() => {
                try {
                  localStorage.removeItem('tf.docs');
                  localStorage.removeItem('tf.active');
                } catch {
                  // ignore
                }
                window.location.reload();
              }}
              style={{
                padding: '6px 12px',
                borderRadius: 6,
                border: '1px solid var(--border, #30363d)',
                background: 'var(--panel-2, #21262d)',
                color: 'var(--text, #e6edf3)',
                cursor: 'pointer',
              }}
            >
              {t('common.errorBoundaryResetTabs')}
            </button>
            <button
              type="button"
              onClick={() => this.setState({ error: null, info: '' })}
              style={{
                padding: '6px 14px',
                borderRadius: 6,
                border: 0,
                background: 'var(--accent, #1f6feb)',
                color: '#ffffff',
                fontWeight: 600,
                cursor: 'pointer',
              }}
            >
              {t('common.errorBoundaryRecover')}
            </button>
          </div>
        </div>
      </div>
    );
  }
}
