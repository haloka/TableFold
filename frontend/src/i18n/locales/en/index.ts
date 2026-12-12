import { app } from './app.ts';
import { common } from './common.ts';
import { dbaTools } from './dbaTools.ts';
import { demo } from './demo.ts';
import { docViews } from './docViews.ts';
import { explorer } from './explorer.ts';
import { inspector } from './inspector.ts';
import { internals } from './internals.ts';
import { modals } from './modals.ts';
import { mongo } from './mongo.ts';
import { monitor } from './monitor.ts';
import { overview } from './overview.ts';
import { plan } from './plan.ts';
import { query } from './query.ts';
import { results } from './results.ts';
import { shell } from './shell.ts';

export const en = {
  app,
  common,
  dbaTools,
  demo,
  docViews,
  explorer,
  inspector,
  internals,
  modals,
  mongo,
  monitor,
  overview,
  plan,
  query,
  results,
  shell,
} as const;

export type EnMessages = typeof en;
