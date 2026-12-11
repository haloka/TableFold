import type { Dialect, WhereBinding } from '../api/client';
import type { GroupInfo } from '../demo/catalog';
import { ymdDaysAgo } from '../demo/catalog';
import { formatBindingLiteral, quoteRedisArg } from './sql';
import { getT } from '../i18n/runtime.ts';

function quote(name: string, dialect: Dialect): string {
  return /^[A-Za-z_]\w*$/.test(name) ? name : dialect === 'postgres' || dialect === 'sqlite' ? `"${name.replace(/"/g, '""')}"` : `\`${name.replace(/`/g, '``')}\``;
}

function resolveDefault(val?: string): string {
  if (!val) return '';
  if (val === 'today') return ymdDaysAgo(0);
  if (val === 'week_ago') return ymdDaysAgo(6);
  return val;
}

/** A safe "SELECT top 200 rows" for a table group or one physical shard. */
export function selectTemplate(g: GroupInfo, physical: string | null, dialect: Dialect, limit = 200): string {
  if (dialect === 'mongodb') {
    const coll = physical ?? g.templateName ?? g.key.replace(/^@/, '');
    const accessor = /^[A-Za-z_]\w*$/.test(coll) ? `db.${coll}` : `db.getCollection(${JSON.stringify(coll)})`;
    return `${accessor}.find({}).sort({ _id: -1 }).limit(${Math.min(limit, 50)})\n`;
  }
  if (dialect === 'redis') {
    if (physical) {
      return `GET ${quoteRedisArg(physical)}\n`;
    }
    if (g.kind === 'single') {
      return `GET ${quoteRedisArg(g.templateName || g.key)}\n`;
    }
    let pattern = g.namePattern || g.key;
    if (g.route?.params?.length) {
      for (const p of g.route.params) {
        pattern = pattern.replace(new RegExp(`\\{${p}\\}`, 'g'), '*');
      }
    } else if (g.key.startsWith('@')) {
      pattern = pattern.replace(/\{[A-Za-z_]\w*\}/g, '*');
    } else {
      pattern = g.key;
    }
    if (!pattern.includes('*')) {
      pattern = `${pattern.replace(/:+$/, '')}:*`;
    }
    return `SCAN 0 MATCH ${quoteRedisArg(pattern)} COUNT ${Math.min(limit, 200)}\n`;
  }
  const pk = g.columns.find((c) => c.pk)?.name;
  const orderCol = pk ?? g.columns.find((c) => /_at$|_time$/.test(c.name))?.name ?? 'id';
  const order = orderCol ? `\nORDER BY ${orderCol} DESC` : '';
  if (physical) {
    return `SELECT *\nFROM ${quote(physical, dialect)}${order}\nLIMIT ${limit};\n`;
  }
  if (g.key.startsWith('@') && g.route) {
    const bindings: WhereBinding[] =
      g.route.whereBindings && g.route.whereBindings.length > 0
        ? g.route.whereBindings
        : g.route.params
            .filter((p) => p !== 'start_date' && p !== 'end_date')
            .map((p) => ({
              param: p,
              column: p,
              op: '=',
              type: p === 'id' || p === 'user_id' || p === 'agent_id' ? 'number' : 'string',
            }));

    const bindingMap = new Map(bindings.map((b) => [b.param, b]));
    const activeParams: [string, string][] =
      g.route.strategy === 'channel_date'
        ? [
            ['channel_id', '101'],
            ['start_date', ymdDaysAgo(6)],
            ['end_date', ymdDaysAgo(0)],
          ]
        : g.route.params
            .filter((p) => {
              const b = bindingMap.get(p);
              return !b?.optional || Boolean(b.default);
            })
            .map((p): [string, string] => {
              const b = bindingMap.get(p);
              const defVal = resolveDefault(b?.default);
              return [p, defVal];
            });

    const hintBody = activeParams.map(([k, v]) => `${k}=${v}`).join(', ');
    const whereParts = bindings
      .filter((b) => !b.optional || Boolean(b.default))
      .map((b) => {
        const col = quote(b.column || b.param, dialect);
        const op = b.op || '=';
        const val = resolveDefault(b.default);
        return `${col} ${op} ${formatBindingLiteral(val, b)}`;
      });

    const whereBlock = whereParts.length > 0 ? `\nWHERE ${whereParts.join('\n  AND ')}` : '';
    return `/*+ SHARD(${hintBody}) */\nSELECT *\nFROM ${g.key}${whereBlock}${order}\nLIMIT ${limit};\n`;
  }
  if (g.kind === 'auto') {
    return `${getT()('query.autoFoldComment', { key: g.key, template: g.templateName })}SELECT *\nFROM ${quote(g.templateName, dialect)}${order}\nLIMIT ${limit};\n`;
  }
  return `SELECT *\nFROM ${quote(g.templateName, dialect)}${order}\nLIMIT ${limit};\n`;
}

export interface Snippet {
  id: string;
  title: string;
  description: string;
  body: string;
}

export function getSnippets(dialect: Dialect = 'mysql'): Snippet[] {
  const t = getT();
  if (dialect === 'redis') {
    return [
      {
        id: 'redis-scan',
        title: t('query.snippetRedisScanTitle'),
        description: t('query.snippetRedisScanDesc'),
        body: `SCAN 0 MATCH "user:*" COUNT 200\n`,
      },
      {
        id: 'redis-view',
        title: t('query.snippetRedisViewTitle'),
        description: t('query.snippetRedisViewDesc'),
        body: `GET "cfg:feature_flags"\n`,
      },
      {
        id: 'redis-hscan',
        title: t('query.snippetRedisHScanTitle'),
        description: t('query.snippetRedisHScanDesc'),
        body: `HSCAN "user:10086:profile" 0 COUNT 100\n`,
      },
      {
        id: 'redis-zrange',
        title: t('query.snippetRedisZRangeTitle'),
        description: t('query.snippetRedisZRangeDesc'),
        body: `ZREVRANGE "leaderboard:global" 0 19 WITHSCORES\n`,
      },
      {
        id: 'redis-xrange',
        title: t('query.snippetRedisXRangeTitle'),
        description: t('query.snippetRedisXRangeDesc'),
        body: `XREVRANGE "stream:trade_events" + - COUNT 50\n`,
      },
      {
        id: 'redis-info',
        title: t('query.snippetRedisInfoTitle'),
        description: t('query.snippetRedisInfoDesc'),
        body: `INFO memory\nSLOWLOG GET 25\n`,
      },
    ];
  }
  if (dialect === 'mongodb') {
    return [
      {
        id: 'mongo-find',
        title: t('query.snippetMongoFindTitle'),
        description: t('query.snippetMongoFindDesc'),
        body: `db.orders.find({ status: "PAID" }).sort({ _id: -1 }).limit(50)\n`,
      },
      {
        id: 'mongo-agg',
        title: t('query.snippetMongoAggTitle'),
        description: t('query.snippetMongoAggDesc'),
        body: `db.orders.aggregate([\n  { $match: { status: "PAID" } },\n  { $group: { _id: "$vipTier", total: { $sum: 1 } } }\n])\n`,
      },
    ];
  }
  return [
    {
      id: 'shard-select',
      title: t('query.snippetShardTitle'),
      description: t('query.snippetShardDesc'),
      body: `/*+ SHARD(channel_id=101, start_date=${ymdDaysAgo(6)}, end_date=${ymdDaysAgo(0)}) */\nSELECT id, status, amount, created_at\nFROM @biz_detail_log\nWHERE status = 'pending'\nORDER BY id DESC\nLIMIT 200;\n`,
    },
    {
      id: 'keyset',
      title: t('query.snippetKeysetTitle'),
      description: t('query.snippetKeysetDesc'),
      body: `SELECT *\nFROM wallet_transactions_037\nWHERE id < 10086 ${t('query.snippetKeysetComment')}\nORDER BY id DESC\nLIMIT 200;\n`,
    },
    {
      id: 'safe-update',
      title: t('query.snippetUpdateTitle'),
      description: t('query.snippetUpdateDesc'),
      body: `${t('query.snippetUpdateComment')}\nSELECT * FROM sys_config WHERE id = 1;\n\nUPDATE sys_config\nSET cfg_value = 'new-value'\nWHERE id = 1\nLIMIT 1;\n`,
    },
    {
      id: 'count-estimate',
      title: t('query.snippetEstRowsTitle'),
      description: t('query.snippetEstRowsDesc'),
      body: `SELECT table_name, table_rows\nFROM information_schema.tables\nWHERE table_schema = DATABASE()\n  AND table_name LIKE 'wallet_transactions_%'\nORDER BY table_rows DESC\nLIMIT 20;\n`,
    },
    {
      id: 'processlist',
      title: t('query.snippetSlowTitle'),
      description: t('query.snippetSlowDesc'),
      body: `SELECT id, user, db, time, state, LEFT(info, 120) AS sql_text\nFROM information_schema.processlist\nWHERE command <> 'Sleep' AND time > 5\nORDER BY time DESC;\n`,
    },
  ];
}
