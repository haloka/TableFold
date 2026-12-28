import type { CSSProperties, ReactElement } from 'react';

const PATHS = {
  chevronDown: <path d="M4 6l4 4 4-4" />,
  chevronRight: <path d="M6 4l4 4-4 4" />,
  database: (
    <>
      <ellipse cx="8" cy="3.5" rx="5" ry="2" />
      <path d="M3 3.5v9c0 1.1 2.2 2 5 2s5-.9 5-2v-9M3 8c0 1.1 2.2 2 5 2s5-.9 5-2" />
    </>
  ),
  table: (
    <>
      <rect x="2" y="3" width="12" height="10" rx="1.5" />
      <path d="M2 6.5h12M6 6.5V13" />
    </>
  ),
  layers: (
    <>
      <path d="M8 2l6 3-6 3-6-3 6-3z" />
      <path d="M2 8l6 3 6-3M2 11l6 3 6-3" />
    </>
  ),
  key: (
    <>
      <circle cx="5.5" cy="10.5" r="2.5" />
      <path d="M7.3 8.7L13 3m-2 2l1.5 1.5" />
    </>
  ),
  column: <rect x="5.5" y="2.5" width="5" height="11" rx="1" />,
  index: <path d="M9 2L4 9h4l-1 5 5-7H8l1-5z" />,
  folder: <path d="M2 4.5A1.5 1.5 0 013.5 3H6l1.5 1.5h5A1.5 1.5 0 0114 6v5.5a1.5 1.5 0 01-1.5 1.5h-9A1.5 1.5 0 012 11.5v-7z" />,
  view: (
    <>
      <path d="M1.5 8S4 3.5 8 3.5 14.5 8 14.5 8 12 12.5 8 12.5 1.5 8 1.5 8z" />
      <circle cx="8" cy="8" r="2" />
    </>
  ),
  fn: <path d="M10 2.5c-2 0-2.5 1-2.8 3L6.3 11c-.3 2-.8 2.5-2.3 2.5M4.5 6.5h5" />,
  search: (
    <>
      <circle cx="7" cy="7" r="4.5" />
      <path d="M10.5 10.5L14 14" />
    </>
  ),
  clock: (
    <>
      <circle cx="8" cy="8" r="6" />
      <path d="M8 5v3l2 1.5" />
    </>
  ),
  play: <path d="M5 3.5v9l7-4.5-7-4.5z" fill="currentColor" stroke="none" />,
  playAll: <path d="M2.5 4v8l5-4-5-4zM8.5 4v8l5-4-5-4z" fill="currentColor" stroke="none" />,
  stop: <rect x="3.5" y="3.5" width="9" height="9" rx="1.5" fill="currentColor" stroke="none" />,
  plan: (
    <>
      <rect x="2" y="2" width="5" height="3.5" rx="1" />
      <rect x="9" y="7" width="5" height="3.5" rx="1" />
      <rect x="9" y="11.5" width="5" height="3" rx="1" />
      <path d="M4.5 5.5v7.5H9M4.5 8.8H9" />
    </>
  ),
  format: <path d="M2.5 4h11M5 8h8.5M5 12h6" />,
  lock: (
    <>
      <rect x="3.5" y="7" width="9" height="7" rx="1.5" />
      <path d="M5.5 7V5a2.5 2.5 0 015 0v2" />
    </>
  ),
  filter: <path d="M2 3h12l-4.5 5.5V13l-3-1.5V8.5L2 3z" />,
  copy: (
    <>
      <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
      <path d="M10.5 5.5V4A1.5 1.5 0 009 2.5H4A1.5 1.5 0 002.5 4v5A1.5 1.5 0 004 10.5h1.5" />
    </>
  ),
  download: <path d="M8 2.5v8m0 0l-3-3m3 3l3-3M3 13.5h10" />,
  columns: (
    <>
      <rect x="2" y="2.5" width="12" height="11" rx="1.5" />
      <path d="M6 2.5v11M10 2.5v11" />
    </>
  ),
  plus: <path d="M8 3v10M3 8h10" />,
  x: <path d="M4 4l8 8M12 4l-8 8" />,
  refresh: <path d="M13 8a5 5 0 11-1.5-3.6M13 2.5V5h-2.5" />,
  warning: (
    <>
      <path d="M8 2.5l6 11H2l6-11z" />
      <path d="M8 7v3M8 12h.01" />
    </>
  ),
  error: (
    <>
      <circle cx="8" cy="8" r="6" />
      <path d="M6 6l4 4M10 6l-4 4" />
    </>
  ),
  check: <path d="M3 8.5l3 3 7-7" />,
  pencil: <path d="M10.5 2.5l3 3L6 13H3v-3l7.5-7.5z" />,
  activity: <path d="M1.5 8h3l2-5 3 10 2-5h3" />,
  pie: (
    <>
      <path d="M7 2.5a5.5 5.5 0 106.5 6.5H7V2.5z" />
      <path d="M9.5 1.5a5 5 0 015 5h-5v-5z" />
    </>
  ),
  braces: (
    <path d="M5.5 2.5c-1.5 0-2 .5-2 2V6c0 1-.5 2-1.5 2 1 0 1.5 1 1.5 2v1.5c0 1.5.5 2 2 2M10.5 2.5c1.5 0 2 .5 2 2V6c0 1 .5 2 1.5 2-1 0-1.5 1-1.5 2v1.5c0 1.5-.5 2-2 2" />
  ),
  route: (
    <>
      <circle cx="4" cy="3.5" r="1.5" />
      <circle cx="12" cy="3.5" r="1.5" />
      <circle cx="8" cy="12.5" r="1.5" />
      <path d="M4 5v1c0 1.5 1.5 2.5 4 3 2.5-.5 4-1.5 4-3V5M8 9v2" />
    </>
  ),
  message: <path d="M2.5 3.5h11v8h-6l-3 2.5v-2.5h-2v-8z" />,
  sun: (
    <>
      <circle cx="8" cy="8" r="3" />
      <path d="M8 1.5v1.5M8 13v1.5M1.5 8H3M13 8h1.5M3.4 3.4l1 1M11.6 11.6l1 1M3.4 12.6l1-1M11.6 4.4l1-1" />
    </>
  ),
  moon: <path d="M13 9.5A5.5 5.5 0 016.5 3a5.5 5.5 0 106.5 6.5z" />,
  external: <path d="M9 2.5h4.5V7M13.5 2.5L7.5 8.5M12 9.5v3A1.5 1.5 0 0110.5 14h-7A1.5 1.5 0 012 12.5v-7A1.5 1.5 0 013.5 4h3" />,
  sliders: (
    <>
      <path d="M2.5 4h6M12.5 4h1M2.5 8h1.5M7 8h6.5M2.5 12h7.5" />
      <circle cx="10.5" cy="4" r="1.5" />
      <circle cx="5.5" cy="8" r="1.5" />
      <circle cx="11.5" cy="12" r="1.5" />
    </>
  ),
  settings: (
    <>
      <circle cx="8" cy="8" r="2.2" />
      <path d="M8 1.8v1.4M8 12.8v1.4M1.8 8h1.4M12.8 8h1.4M3.6 3.6l1 1M11.4 11.4l1 1M3.6 12.4l1-1M11.4 4.6l1-1" />
    </>
  ),
  shield: <path d="M8 1.8l5 2v4c0 3.2-2.1 5.4-5 6.4-2.9-1-5-3.2-5-6.4v-4l5-2z" />,
  trash: (
    <>
      <path d="M3 4.5h10M6 4.5V3h4v1.5M4.5 4.5v8.5h7V4.5" />
    </>
  ),
  globe: (
    <>
      <circle cx="8" cy="8" r="6" />
      <path d="M2 8h12M8 2c1.8 1.8 2.8 3.9 2.8 6S9.8 12.2 8 14c-1.8-1.8-2.8-3.9-2.8-6S6.2 3.8 8 2z" />
    </>
  ),
  save: (
    <>
      <path d="M3 2.5h8l2.5 2.5v8.5a1 1 0 01-1 1h-9a1 1 0 01-1-1v-10a1 1 0 011-1z" />
      <path d="M5.5 2.5v3.5h5V2.5M5 14v-4.5h6V14" />
    </>
  ),
  file: (
    <>
      <path d="M3.5 2h6L13 5.5V14H3.5V2z" />
      <path d="M9.5 2v3.5H13" />
    </>
  ),
  upload: <path d="M8 10.5v-8m0 0l-3 3m3-3l3 3M3 13.5h10" />,
  pin: <path d="M4.5 2.5h7v11L8 11l-3.5 2.5v-11z" />,
  terminal: (
    <>
      <path d="M2.5 4.5L6.5 8l-4 3.5" />
      <path d="M8 11.5h5.5" />
    </>
  ),
  moreHorizontal: (
    <>
      <circle cx="3.5" cy="8" r="1.1" fill="currentColor" stroke="none" />
      <circle cx="8" cy="8" r="1.1" fill="currentColor" stroke="none" />
      <circle cx="12.5" cy="8" r="1.1" fill="currentColor" stroke="none" />
    </>
  ),
  server: (
    <>
      <rect x="2.2" y="2.5" width="11.6" height="4.5" rx="1.2" />
      <rect x="2.2" y="9" width="11.6" height="4.5" rx="1.2" />
      <circle cx="5" cy="4.75" r="0.8" fill="currentColor" stroke="none" />
      <circle cx="5" cy="11.25" r="0.8" fill="currentColor" stroke="none" />
    </>
  ),
  groupEnv: (
    <>
      <rect x="2" y="2.2" width="12" height="3.8" rx="1" />
      <path d="M3.5 6v6.5h2.5M3.5 9.2h2.5M8 9.2h5.5M8 12.5h5.5" />
    </>
  ),
  info: (
    <>
      <circle cx="8" cy="8" r="6" />
      <path d="M8 7.2v4.3M8 4.8h.01" />
    </>
  ),
  cpu: (
    <>
      <rect x="4" y="4" width="8" height="8" rx="1.2" />
      <path d="M6 1.8v2.2M10 1.8v2.2M6 12v2.2M10 12v2.2M1.8 6H4M1.8 10H4M12 6h2.2M12 10h2.2" />
    </>
  ),
  zap: <path d="M9 1.8L3.2 9H8l-1 5.2L12.8 7H8l1-5.2z" />,
  barChart: (
    <>
      <path d="M2.5 13.5h11" />
      <rect x="3.5" y="7.5" width="2.2" height="6" rx="0.5" />
      <rect x="6.9" y="3.5" width="2.2" height="10" rx="0.5" />
      <rect x="10.3" y="5.5" width="2.2" height="8" rx="0.5" />
    </>
  ),
  arrowUpRight: <path d="M4.5 11.5l7-7M5.5 4.5h6v6" />,
  star: <path d="M8 2l1.8 3.8 4.2.6-3 3 .7 4.2L8 11.6l-3.7 2 .7-4.2-3-3 4.2-.6L8 2z" />,
  starFilled: <path d="M8 2l1.8 3.8 4.2.6-3 3 .7 4.2L8 11.6l-3.7 2 .7-4.2-3-3 4.2-.6L8 2z" fill="currentColor" />,
  radio: (
    <>
      <circle cx="8" cy="8" r="1.5" fill="currentColor" stroke="none" />
      <path d="M5.2 10.8a4 4 0 010-5.6M10.8 5.2a4 4 0 010 5.6M3.1 12.9a7 7 0 010-9.8M12.9 3.1a7 7 0 010 9.8" />
    </>
  ),
  code: <path d="M5.5 4.5L2 8l3.5 3.5M10.5 4.5L14 8l-3.5 3.5M9 3l-2 10" />,
  panelLeft: (
    <>
      <rect x="2" y="2.5" width="12" height="11" rx="1.5" />
      <path d="M6 2.5v11" />
    </>
  ),
} satisfies Record<string, ReactElement>;

export type IconName = keyof typeof PATHS;

interface IconProps {
  name: IconName;
  size?: number;
  style?: CSSProperties;
  className?: string;
}

export function Icon({ name, size = 16, style, className }: IconProps) {
  return (
    <svg
      className={className ? `i ${className}` : 'i'}
      width={size}
      height={size}
      viewBox="0 0 16 16"
      aria-hidden="true"
      style={style}
    >
      {PATHS[name]}
    </svg>
  );
}
