import { useEffect, useRef } from 'react';
import { Icon } from './Icon';

export interface ConfirmDialogRequest {
  title: string;
  message: string;
  detail?: string;
  tone?: 'warn' | 'danger' | 'info';
  confirmLabel: string;
  confirmVariant?: 'primary' | 'danger';
  secondaryLabel?: string;
  secondaryVariant?: 'danger' | 'ghost';
  cancelLabel?: string;
  onConfirm: () => void;
  onSecondary?: () => void;
  onCancel?: () => void;
}

export function ConfirmDialog({ req, onClose }: { req: ConfirmDialogRequest; onClose: () => void }) {
  const confirmRef = useRef<HTMLButtonElement | null>(null);

  useEffect(() => {
    confirmRef.current?.focus();
  }, []);

  const iconName = req.tone === 'info' ? 'message' : 'warning';
  const iconColor =
    req.tone === 'danger' || req.confirmVariant === 'danger'
      ? 'var(--danger)'
      : req.tone === 'info'
        ? 'var(--accent-text)'
        : 'var(--warn)';

  return (
    <div
      className="scrim"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) {
          onClose();
          req.onCancel?.();
        }
      }}
    >
      <div
        className="dialog confirm"
        role="alertdialog"
        aria-modal="true"
        aria-labelledby="tf-confirm-title"
        onKeyDown={(e) => {
          if (e.key === 'Escape') {
            e.stopPropagation();
            onClose();
            req.onCancel?.();
          }
        }}
      >
        <div className="confirm-head">
          <Icon name={iconName} size={17} style={{ color: iconColor }} />
          <h2 id="tf-confirm-title">{req.title}</h2>
        </div>
        <div className="confirm-body">
          <div style={{ fontSize: 13, lineHeight: 1.5, color: 'var(--text-2)' }}>{req.message}</div>
          {req.detail && req.detail.trim() && <pre className="confirm-preview">{req.detail}</pre>}
          <div className="confirm-actions" style={req.secondaryLabel ? { justifyContent: 'space-between' } : undefined}>
            <button
              type="button"
              className="btn ghost"
              onClick={() => {
                onClose();
                req.onCancel?.();
              }}
            >
              {req.cancelLabel || 'Cancel'}
            </button>
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
              {req.secondaryLabel && req.onSecondary && (
                <button
                  type="button"
                  className={`btn ${req.secondaryVariant === 'ghost' ? 'ghost' : 'danger'}`}
                  onClick={() => {
                    onClose();
                    req.onSecondary?.();
                  }}
                >
                  {req.secondaryLabel}
                </button>
              )}
              <button
                ref={confirmRef}
                type="button"
                className={`btn ${req.confirmVariant === 'danger' ? 'danger' : 'primary'}`}
                onClick={() => {
                  onClose();
                  req.onConfirm();
                }}
              >
                {req.confirmLabel}
              </button>
            </span>
          </div>
        </div>
      </div>
    </div>
  );
}
