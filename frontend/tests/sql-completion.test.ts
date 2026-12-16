import assert from 'node:assert/strict';
import test from 'node:test';
import { analyzeSqlCompletion, findEnclosingMongoCall, isUnboundedWrite, quoteRedisArg, referencedTables, sortRedisDbs, splitStatements, statementKind, tableAliases, tokenizeRedisArgs } from '../src/lib/sql.ts';
import {
  ejsonToShellLiteral,
  formatJsonPreservingLiterals,
  parseSimpleFindMql,
  tryBuildFindMql,
  tryEncodeMongoValueToEjson,
} from '../src/lib/mongoHelpers.ts';
import {
  buildRedisPrefixTree,
  buildRedisSearchPrefixTree,
  hasRedisGlobMeta,
  matchRedisFilter,
  splitConcreteRedisKeySegments,
  splitRedisPatternSegments,
} from '../src/lib/redisTree.ts';
import { resolveTable, type GroupInfo } from '../src/demo/catalog.ts';

function analyzeAtMarker(markedSql: string, dialect: 'mysql' | 'postgres' | 'sqlite' = 'mysql') {
  const pos = markedSql.indexOf('|');
  assert.notEqual(pos, -1, `missing | marker in: ${markedSql}`);
  const sql = markedSql.slice(0, pos) + markedSql.slice(pos + 1);
  const before = sql.slice(0, pos);
  const m = /(?:[`"][^`"\n]+[`"]\.)?[@\w.]*$/.exec(before);
  const wordFrom = m ? pos - m[0].length : pos;
  return analyzeSqlCompletion(sql, pos, wordFrom, dialect);
}

test('user screenshot query: blocks string literals and completes columns/keywords/tables accurately', () => {
  // Inside closed string literal '60301' -> never suggest tables/columns
  assert.equal(
    analyzeAtMarker("SELECT * from roomcard_game_result where period ='20261208091' and room_id='60301|'").role,
    'none'
  );
  // Inside unclosed string literal '60301 -> never suggest tables/columns
  assert.equal(
    analyzeAtMarker("SELECT * from roomcard_game_result where period ='20261208091' and room_id='60301|").role,
    'none'
  );
  // Inside first string literal '20261208091'
  assert.equal(
    analyzeAtMarker("SELECT * from roomcard_game_result where period ='2026|1208091' and room_id='60301'").role,
    'none'
  );
  // Column position after WHERE
  assert.equal(
    analyzeAtMarker("SELECT * from roomcard_game_result where p|").role,
    'expression'
  );
  // Column position after AND
  assert.equal(
    analyzeAtMarker("SELECT * from roomcard_game_result where period ='20261208091' and r|").role,
    'expression'
  );
  // Keyword position after string literal
  assert.equal(
    analyzeAtMarker("SELECT * from roomcard_game_result where period ='20261208091' a|").role,
    'keyword'
  );
  // Table position after FROM
  assert.equal(
    analyzeAtMarker("SELECT * from r|").role,
    'table'
  );
});

test('numeric literals and LIMIT clause suppress autocomplete', () => {
  assert.equal(analyzeAtMarker('SELECT * FROM tbl WHERE room_id = 60301|').role, 'none');
  assert.equal(analyzeAtMarker('SELECT * FROM tbl WHERE price > 12.34|').role, 'none');
  assert.equal(analyzeAtMarker('SELECT * FROM tbl LIMIT 200|').role, 'none');
  assert.equal(analyzeAtMarker('SELECT * FROM tbl LIMIT |').role, 'none');
});

test('quoted strings vs quoted identifiers across dialects', () => {
  // MySQL treats double quotes as string literals
  assert.equal(analyzeAtMarker('SELECT * FROM tbl WHERE room_id = "60301|', 'mysql').role, 'none');
  assert.equal(analyzeAtMarker('SELECT * FROM tbl WHERE room_id = "60301|"', 'mysql').role, 'none');

  // PostgreSQL treats double quotes as quoted identifiers
  const pgQuoted = analyzeAtMarker('SELECT * FROM tbl WHERE "room_id|', 'postgres');
  assert.equal(pgQuoted.inQuotedIdent, true);
  assert.equal(pgQuoted.role, 'expression');

  // Backticks are always quoted identifiers
  const btQuoted = analyzeAtMarker('SELECT * FROM tbl WHERE `per|', 'mysql');
  assert.equal(btQuoted.inQuotedIdent, true);
  assert.equal(btQuoted.role, 'expression');
});

test('comments and SHARD hints', () => {
  assert.equal(analyzeAtMarker('-- select * from r|').role, 'none');
  assert.equal(analyzeAtMarker('# comment from r|', 'mysql').role, 'none');
  assert.equal(analyzeAtMarker('SELECT /* block from r| */ * FROM tbl').role, 'none');

  const hintKey = analyzeAtMarker('/*+ SHARD(ch|) */ SELECT * FROM @biz_detail_log');
  assert.equal(hintKey.role, 'shard_hint');
  assert.deepEqual(hintKey.hintUsedParams, []);

  const hintSecondKey = analyzeAtMarker('/*+ SHARD(channel_id=101, st|) */ SELECT * FROM @biz_detail_log');
  assert.equal(hintSecondKey.role, 'shard_hint');
  assert.deepEqual(hintSecondKey.hintUsedParams, ['channel_id']);

  const hintVal = analyzeAtMarker('/*+ SHARD(channel_id=101|) */ SELECT * FROM @biz_detail_log');
  assert.equal(hintVal.role, 'none');
});

test('clauses, subqueries, functions, aliases, and DDL/DML positions', () => {
  assert.equal(analyzeAtMarker('INSERT INTO tbl (col1, |)').role, 'column_only');
  assert.equal(analyzeAtMarker('INSERT INTO db.tbl (col1, |)').role, 'column_only');
  assert.equal(analyzeAtMarker('INSERT INTO tbl (a, b) VALUES (1, 2) ON DUPLICATE KEY UPDATE c|').role, 'expression');
  assert.equal(analyzeAtMarker('SELECT EXTRACT(YEAR FROM c|) FROM tbl').role, 'expression');
  assert.equal(analyzeAtMarker('SELECT count(*) AS | FROM tbl').role, 'alias_def');
  assert.equal(analyzeAtMarker('SELECT * FROM tbl AS |').role, 'alias_def');
  assert.equal(analyzeAtMarker('SELECT CAST(x AS |) FROM tbl').role, 'keyword');
  assert.equal(analyzeAtMarker('SELECT * FROM (SELECT c|) sub').role, 'expression');
  assert.equal(analyzeAtMarker('SELECT * FROM tbl WHERE col NOT |').role, 'keyword');
  assert.equal(analyzeAtMarker('SELECT * FROM tbl WHERE NOT c|').role, 'expression');

  const afterTbl = analyzeAtMarker('SELECT * FROM tbl r|');
  assert.equal(afterTbl.role, 'keyword');
  assert.equal(afterTbl.afterTableTarget, true);
});

test('referencedTables and tableAliases handle comments, strings, comma joins, DESC, and ON DUPLICATE KEY UPDATE', () => {
  const sql = `
    SELECT EXTRACT(YEAR FROM created_at) AS yr, a.id
    FROM app_db.orders_001 a, users AS u
    JOIN profiles p ON p.user_id = u.id
    WHERE a.note = 'FROM fake_table JOIN fake_join'
    ORDER BY a.id DESC
    LIMIT 10
  `;
  assert.deepEqual(referencedTables(sql), ['orders_001', 'users', 'profiles']);
  assert.deepEqual(tableAliases(sql), {
    a: 'orders_001',
    u: 'users',
    p: 'profiles',
  });

  const upsert = 'INSERT INTO roomcard_game_result (id, period) VALUES (1, "2026") ON DUPLICATE KEY UPDATE period = VALUES(period)';
  assert.deepEqual(referencedTables(upsert, 'mysql'), ['roomcard_game_result']);

  const descSql = 'DESC roomcard_game_result;';
  assert.deepEqual(referencedTables(descSql), ['roomcard_game_result']);
});

test('resolveTable prioritizes exact single-table match over prefix match and is case-insensitive', () => {
  const groups: GroupInfo[] = [
    {
      key: 'roomcard_*',
      displayName: 'roomcard_*',
      kind: 'auto',
      count: 100,
      templateName: 'roomcard_001',
      namePattern: 'roomcard_*',
      matcher: /^roomcard_(\d+)+$/,
      columns: [{ name: 'shard_col', type: 'int' }],
      indexes: [],
      estimatedRows: 0,
      dataBytes: 0,
      indexBytes: 0,
    },
    {
      key: 'roomcard_game_result',
      displayName: 'roomcard_game_result',
      kind: 'single',
      count: 1,
      templateName: 'roomcard_game_result',
      namePattern: 'roomcard_game_result',
      matcher: /^roomcard_game_result$/i,
      columns: [
        { name: 'id', type: 'bigint', pk: true },
        { name: 'period', type: 'varchar(32)' },
        { name: 'room_id', type: 'varchar(32)' },
      ],
      indexes: [],
      estimatedRows: 0,
      dataBytes: 0,
      indexBytes: 0,
    },
    {
      key: '@biz_detail_log',
      displayName: '@biz_detail_log',
      kind: 'rule',
      count: 10,
      templateName: 'biz_detail_log_101_20261207',
      namePattern: 'biz_detail_log_{ch}_{ymd}',
      matcher: /^biz_detail_log_\d+_\d{8}$/i,
      columns: [{ name: 'channel_id', type: 'int' }],
      indexes: [],
      estimatedRows: 0,
      dataBytes: 0,
      indexBytes: 0,
    },
  ];

  const exactUpper = resolveTable('`ROOMCARD_GAME_RESULT`', groups);
  assert.equal(exactUpper?.group.key, 'roomcard_game_result');
  assert.equal(exactUpper?.physical, 'ROOMCARD_GAME_RESULT');

  const logical = resolveTable('@BIZ_DETAIL_LOG', groups);
  assert.equal(logical?.group.key, '@biz_detail_log');
  assert.equal(logical?.physical, null);
});

test('splitStatements, statementKind, and isUnboundedWrite respect dialect string escaping', () => {
  const sql = "SELECT 'C:\\'; DELETE FROM users;";

  for (const d of ['sqlite', 'postgres'] as const) {
    const stmts = splitStatements(sql, d);
    assert.equal(stmts.length, 2, `${d} should split into 2 statements`);
    assert.equal(statementKind(stmts[0].text, d), 'query');
    assert.equal(statementKind(stmts[1].text, d), 'write');
    assert.equal(isUnboundedWrite(stmts[1].text, d), true);
  }

  for (const d of ['mysql', 'mariadb'] as const) {
    const stmts = splitStatements(sql, d as unknown as 'mysql');
    assert.equal(stmts.length, 1, `${d} treats \\' as escaped quote inside string literal`);
    assert.equal(statementKind(stmts[0].text, d as unknown as 'mysql'), 'query');
  }
});

test('MongoDB MQL multi-line statement splitting and statementKind', () => {
  const mql = `use shop_mongo
db.orders
  .find({ status: "PAID" })
  .sort({ _id: -1 })
  .limit(20)
db.orders.updateMany({}, { $set: { archived: true } })`;

  const stmts = splitStatements(mql, 'mongodb');
  assert.equal(stmts.length, 3);
  assert.equal(stmts[0].text.trim(), 'use shop_mongo');
  assert.ok(stmts[1].text.includes('.sort({ _id: -1 })') && stmts[1].text.includes('.limit(20)'));
  assert.equal(statementKind(stmts[1].text, 'mongodb'), 'query');
  assert.equal(statementKind(stmts[2].text, 'mongodb'), 'write');
  assert.equal(isUnboundedWrite(stmts[2].text, 'mongodb'), true);
});

test('Redis helpers: natural DB sort, argument quoting, VIEW kind, and namespace prefix tree', () => {
  assert.deepEqual(sortRedisDbs(['db10', 'db2', 'db0', 'db15', 'db1']), ['db0', 'db1', 'db2', 'db10', 'db15']);
  assert.equal(quoteRedisArg('{testCacheMap}:redisson_options'), '{testCacheMap}:redisson_options');
  assert.equal(quoteRedisArg('key with "quotes"'), '"key with \\"quotes\\""');
  assert.equal(quoteRedisArg('--leading:dash'), '"--leading:dash"');
  assert.equal(quoteRedisArg(''), '""');
  assert.deepEqual(
    tokenizeRedisArgs(`SET ${quoteRedisArg('--k')} ${quoteRedisArg('line1\nline2\t"ok"')}`),
    ['SET', '--k', 'line1\nline2\t"ok"']
  );
  assert.equal(statementKind('VIEW "{testCacheMap}:redisson_options"', 'redis'), 'query');

  assert.deepEqual(splitRedisPatternSegments('order:lock:*'), ['order', 'lock:*']);
  assert.deepEqual(splitRedisPatternSegments('star:gameId:*:betc'), ['star', 'gameId', '*:betc']);
  assert.deepEqual(splitRedisPatternSegments('{testCacheMap}:redisson_options'), ['{testCacheMap}', 'redisson_options']);

  const dummyGroup = (partial: Partial<GroupInfo> & { key: string; count: number; namePattern: string }): GroupInfo => ({
    displayName: partial.key,
    kind: partial.kind ?? 'auto',
    templateName: partial.templateName ?? partial.key,
    matcher: /.*/,
    columns: [],
    indexes: [],
    estimatedRows: 0,
    dataBytes: 0,
    indexBytes: 0,
    ...partial,
  });

  const tree = buildRedisPrefixTree([
    dummyGroup({ key: 'star:gameId:*:betc', count: 9, namePattern: 'star:gameId:*:betc' }),
    dummyGroup({ key: 'star:count:*', count: 8, namePattern: 'star:count:*' }),
    dummyGroup({ key: 'cfg:feature_flags', kind: 'single', count: 1, namePattern: 'cfg:feature_flags', templateName: 'cfg:feature_flags' }),
  ]);
  assert.equal(tree.length, 2);
  assert.equal(tree[0].kind, 'folder');
  if (tree[0].kind === 'folder') {
    assert.equal(tree[0].label, 'star');
    assert.equal(tree[0].keyCount, 17);
    assert.equal(tree[0].children.length, 2);
  }

  assert.equal(hasRedisGlobMeta('gamelist'), false);
  assert.equal(hasRedisGlobMeta('game:*:list'), true);
  assert.equal(matchRedisFilter('GameList:featured', 'gamelist', true), true);
  assert.equal(matchRedisFilter('GameList:featured', 'gamelist', false), false);
  assert.equal(matchRedisFilter('app:gamelist:cn', 'app:*:cn', true), true);
  assert.deepEqual(splitConcreteRedisKeySegments('app:{tag:1}:*:item'), ['app', '{tag:1}', '*', 'item']);

  const searchTree = buildRedisSearchPrefixTree([
    { key: 'app:gamelist:cn', type: 'string', pttlMs: -1, slot: 1 },
    { key: 'app:*:special', type: 'hash', pttlMs: 1000, slot: 2 },
    { key: 'cfg:{g1:v1}:list', type: 'string', pttlMs: -1, slot: 3 },
  ]);
  assert.equal(searchTree.length, 2);
  assert.equal(searchTree[0].kind, 'folder');
  if (searchTree[0].kind === 'folder') {
    assert.equal(searchTree[0].label, 'app');
    assert.equal(searchTree[0].keyCount, 2);
    assert.equal(searchTree[0].children.length, 2);
  }
});

test('MongoDB DDL statementKind, linear findEnclosingMongoCall (no ReDoS), and strict EJSON input encoding', () => {
  assert.equal(statementKind('db.orders_v2.renameCollection("orders", true)', 'mongodb'), 'ddl');
  assert.equal(statementKind('db.orders.compact()', 'mongodb'), 'ddl');
  assert.equal(statementKind('db.createView("v_orders", "orders", [])', 'mongodb'), 'ddl');
  assert.equal(statementKind('db.orders.validate({ full: true })', 'mongodb'), 'ddl');
  assert.equal(statementKind('db.runCommand({ drop: "orders" })', 'mongodb'), 'ddl');
  assert.equal(statementKind('db.adminCommand({ ping: 1 })', 'mongodb'), 'query');

  // Linear completion scanner must finish rapidly on long chained scripts (ReDoS regression).
  const repeated = Array.from({ length: 20 }, () => 'db.orders.find({}).sort({ _id: -1 }).limit(50)').join('\n') + '\ndb.orders.find({ status: "A" }).so';
  const t0 = performance.now();
  const enc = findEnclosingMongoCall(repeated);
  const elapsedMs = performance.now() - t0;
  assert.ok(elapsedMs < 50, `findEnclosingMongoCall took ${elapsedMs.toFixed(1)}ms`);
  assert.deepEqual(enc, {
    collection: 'orders',
    method: '',
    argIndex: 0,
    inOpenCall: false,
    chainPrefix: 'so',
  });

  const openCall = findEnclosingMongoCall('db.getSiblingDB("shop").orders.find({ a: 1 }, { ');
  assert.deepEqual(openCall, {
    collection: 'orders',
    method: 'find',
    argIndex: 1,
    inOpenCall: true,
    chainPrefix: null,
  });

  // Strict BSON input validation must reject malformed values rather than turning them into 0/{}/[].
  assert.equal(tryEncodeMongoValueToEjson('1,000', 'Int64').ok, false);
  assert.equal(tryEncodeMongoValueToEjson('12O', 'Int64').ok, false);
  assert.equal(tryEncodeMongoValueToEjson('3,5', 'Double').ok, false);
  assert.equal(tryEncodeMongoValueToEjson('{ city: "Paris" }', 'Object').ok, false);
  assert.equal(tryEncodeMongoValueToEjson('[1, 2', 'Array').ok, false);
  assert.deepEqual(tryEncodeMongoValueToEjson('+7', 'Int64'), { ok: true, ejson: '{"$numberLong":"7"}' });
  assert.deepEqual(tryEncodeMongoValueToEjson('9007199254740993', 'Int64'), { ok: true, ejson: '{"$numberLong":"9007199254740993"}' });
  assert.deepEqual(tryEncodeMongoValueToEjson('10', 'Double'), { ok: true, ejson: '{"$numberDouble":"10.0"}' });
  assert.deepEqual(tryEncodeMongoValueToEjson('', 'Null'), { ok: true, ejson: 'null' });

  // Token-preserving JSON pretty-printer keeps 64-bit integers and 10.0 floats exact.
  const formatted = formatJsonPreservingLiterals('{"_id":1234567890123456789,"price":10.0}', 2);
  assert.ok(formatted.includes('1234567890123456789'));
  assert.ok(formatted.includes('10.0'));

  // String fields must preserve leading/trailing whitespace and surrounding quotes verbatim.
  assert.deepEqual(tryEncodeMongoValueToEjson('  padded  ', 'String'), { ok: true, ejson: '"  padded  "' });
  assert.deepEqual(tryEncodeMongoValueToEjson(' ', 'String'), { ok: true, ejson: '" "' });
  assert.deepEqual(tryEncodeMongoValueToEjson('"VIP"', 'String'), { ok: true, ejson: '"\\"VIP\\""' });

  // ejsonToShellLiteral converts Int32, Double, UUID, Binary, and compound objects accurately.
  assert.equal(ejsonToShellLiteral('{"$numberInt":"42"}'), 'NumberInt(42)');
  assert.equal(ejsonToShellLiteral('{"$numberDouble":"10.0"}'), 'NumberDouble("10.0")');
  assert.equal(ejsonToShellLiteral('{"$uuid":"550e8400-e29b-41d4-a716-446655440000"}'), 'UUID("550e8400-e29b-41d4-a716-446655440000")');
  assert.equal(ejsonToShellLiteral('{"$minKey":1}'), 'MinKey');
  assert.equal(
    ejsonToShellLiteral('{"tenant":1,"seq":{"$numberLong":"9007199254740993"}}'),
    '{ tenant: 1, seq: NumberLong("9007199254740993") }'
  );

  // MongoFilterBar parser & builder preserve comments/semicolons, support getSiblingDB, and reject injections.
  const sibSql = '// recent archived orders\ndb.getSiblingDB("archive").getCollection("fs.files").find({ name: /a)b;c/i }).limit(10);';
  const parsedSib = parseSimpleFindMql(sibSql);
  assert.ok(parsedSib);
  assert.equal(parsedSib.hadTrailingSemicolon, true);
  assert.equal(parsedSib.accessor, 'db.getSiblingDB("archive").getCollection("fs.files")');
  assert.equal(parsedSib.filter, '{ name: /a)b;c/i }');
  const rebuilt = tryBuildFindMql(parsedSib, '{ name: "ok" }', '', '', '25');
  assert.deepEqual(rebuilt, {
    ok: true,
    sql: '// recent archived orders\ndb.getSiblingDB("archive").getCollection("fs.files").find({ name: "ok" }).limit(25);',
  });
  assert.equal(tryBuildFindMql(parsedSib, '{}); db.orders.drop(); //', '', '', '').ok, false);
  assert.equal(tryBuildFindMql(parsedSib, '{ a: 1 }, { b: 1 }', '', '', '').ok, false);
  assert.equal(tryBuildFindMql(parsedSib, '{ a: 1 }', '', '', '10); db.orders.drop()').ok, false);
});
