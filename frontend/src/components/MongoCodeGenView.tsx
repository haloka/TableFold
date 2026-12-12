import { useEffect, useMemo, useState } from 'react';
import { type MongoCodegenResult, mongoGenerateCodeBackend } from '../api/client';
import { useI18n } from '../i18n';
import { Icon } from './Icon';

export type CodegenLang = 'java-spring' | 'java-driver' | 'go' | 'nodejs' | 'python';

interface MongoCodeGenViewProps {
  db: string;
  script: string;
  demoMode: boolean;
  onCopy: (text: string, what: string) => void;
}

const LANG_OPTIONS: Array<{ id: CodegenLang; label: string; ext: string }> = [
  { id: 'java-spring', label: 'Java · Spring Data', ext: 'java' },
  { id: 'java-driver', label: 'Java · Mongo Driver', ext: 'java' },
  { id: 'go', label: 'Go · mongo-driver/v2', ext: 'go' },
  { id: 'nodejs', label: 'Node.js · Official', ext: 'js' },
  { id: 'python', label: 'Python · PyMongo', ext: 'py' },
];

function extractCollFromScript(script: string): string {
  const m =
    script.match(/db\.getCollection\(\s*['"]([^'"]+)['"]\s*\)/) ||
    script.match(/\bdb\.([A-Za-z_]\w*)\b/);
  return m?.[1] || 'collection';
}

function buildDemoDriverCode(
  db: string,
  script: string,
  lang: CodegenLang,
  includeImports: boolean,
  style: 'builder' | 'raw'
): MongoCodegenResult {
  const coll = extractCollFromScript(script);
  const mappings: string[] = [];
  if (script.includes('ObjectId')) mappings.push('ObjectId -> driver OID');
  if (script.includes('ISODate')) mappings.push('ISODate -> UTC Date/Instant');
  if (script.includes('NumberDecimal')) mappings.push('NumberDecimal -> Decimal128');
  if (script.includes('NumberLong')) mappings.push('NumberLong -> int64/long');

  const isAgg = /\.aggregate\s*\(/.test(script);
  const warnings = isAgg && style === 'builder' ? ['Complex $stage operators preserved via raw Document/BSON helpers.'] : undefined;

  let code = '';
  if (lang === 'java-spring') {
    code = [
      ...(includeImports
        ? [
            'import org.springframework.data.mongodb.core.MongoTemplate;',
            'import org.springframework.data.mongodb.core.query.BasicQuery;',
            'import org.bson.Document;',
            '',
          ]
        : []),
      isAgg
        ? `// Generated from ${db}.${coll}.aggregate(...)`
        : `BasicQuery query = new BasicQuery("{ /* parsed from ${coll} */ }");`,
      isAgg
        ? `List<Document> results = mongoTemplate.aggregate(Aggregation.newAggregation(/* stages */), "${coll}", Document.class).getMappedResults();`
        : `List<Document> results = mongoTemplate.find(query.limit(50), Document.class, "${coll}");`,
    ].join('\n');
  } else if (lang === 'java-driver') {
    code = [
      ...(includeImports
        ? [
            'import com.mongodb.client.MongoCollection;',
            'import com.mongodb.client.model.Filters;',
            'import org.bson.Document;',
            '',
          ]
        : []),
      `MongoCollection<Document> col = mongoClient.getDatabase("${db}").getCollection("${coll}");`,
      isAgg
        ? `List<Document> results = col.aggregate(List.of(Document.parse("{ \\"$match\\": {} }"))).into(new ArrayList<>());`
        : `List<Document> results = col.find(${style === 'raw' ? 'Document.parse("{}")' : 'Filters.empty()'}).limit(50).into(new ArrayList<>());`,
    ].join('\n');
  } else if (lang === 'go') {
    code = [
      ...(includeImports
        ? [
            'import (',
            '\t"context"',
            '\t"go.mongodb.org/mongo-driver/v2/bson"',
            '\t"go.mongodb.org/mongo-driver/v2/mongo"',
            '\t"go.mongodb.org/mongo-driver/v2/mongo/options"',
            ')',
            '',
          ]
        : []),
      `coll := client.Database("${db}").Collection("${coll}")`,
      isAgg
        ? `cursor, err := coll.Aggregate(ctx, mongo.Pipeline{bson.D{{Key: "$match", Value: bson.D{}}}})`
        : `cursor, err := coll.Find(ctx, bson.D{}, options.Find().SetLimit(50))`,
    ].join('\n');
  } else if (lang === 'nodejs') {
    code = [
      ...(includeImports
        ? [`const { ObjectId, Decimal128 } = require('mongodb');`, '']
        : []),
      `const coll = client.db(${JSON.stringify(db)}).collection(${JSON.stringify(coll)});`,
      isAgg
        ? `const docs = await coll.aggregate([{ $match: {} }, { $limit: 50 }]).toArray();`
        : `const docs = await coll.find({}).limit(50).toArray();`,
    ].join('\n');
  } else {
    code = [
      ...(includeImports
        ? ['from bson import ObjectId, Decimal128', 'from datetime import datetime, timezone', '']
        : []),
      `coll = client[${JSON.stringify(db)}][${JSON.stringify(coll)}]`,
      isAgg
        ? `docs = list(coll.aggregate([{"$match": {}}, {"$limit": 50}]))`
        : `docs = list(coll.find({}).limit(50))`,
    ].join('\n');
  }

  return {
    language: lang,
    code,
    fallbackRaw: Boolean(isAgg || style === 'raw'),
    warnings,
    typeMappings: mappings,
  };
}

export function MongoCodeGenView({ db, script, demoMode, onCopy }: MongoCodeGenViewProps) {
  const { t } = useI18n();
  const [lang, setLang] = useState<CodegenLang>('go');
  const [includeImports, setIncludeImports] = useState(true);
  const [style, setStyle] = useState<'builder' | 'raw'>('builder');
  const [result, setResult] = useState<MongoCodegenResult | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const activeLangMeta = useMemo(
    () => LANG_OPTIONS.find((o) => o.id === lang) ?? LANG_OPTIONS[0],
    [lang]
  );

  useEffect(() => {
    let live = true;
    const trimmed = script.trim();
    if (!trimmed) {
      setResult(null);
      setErr(null);
      return;
    }

    const timer = setTimeout(() => {
      if (demoMode) {
        if (live) {
          setResult(buildDemoDriverCode(db, trimmed, lang, includeImports, style));
          setErr(null);
          setBusy(false);
        }
        return;
      }
      setBusy(true);
      setErr(null);
      mongoGenerateCodeBackend(db, trimmed, lang, { includeImports, style })
        .then((res) => {
          if (live) {
            setResult(res);
            setBusy(false);
          }
        })
        .catch((e) => {
          if (live) {
            setErr(e instanceof Error ? e.message : String(e));
            setResult(buildDemoDriverCode(db, trimmed, lang, includeImports, style));
            setBusy(false);
          }
        });
    }, 180);

    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [db, script, lang, includeImports, style, demoMode]);

  const exportFile = () => {
    if (!result?.code) return;
    const coll = extractCollFromScript(script);
    const blob = new Blob([result.code], { type: 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `${coll}_${lang}.${activeLangMeta.ext}`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  };

  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0, background: 'var(--bg)' }}>
      <div className="toolbar" style={{ gap: 10, borderTop: 'none', flexWrap: 'wrap' }}>
        <label style={{ display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
          <span className="muted">{t('mongo.codegenLangLabel')}</span>
          <select
            className="select"
            value={lang}
            onChange={(e) => setLang(e.target.value as CodegenLang)}
          >
            {LANG_OPTIONS.map((o) => (
              <option key={o.id} value={o.id}>
                {o.label}
              </option>
            ))}
          </select>
        </label>

        <div style={{ display: 'inline-flex', gap: 4 }} role="group">
          <button
            type="button"
            className={`btn sm ${style === 'builder' ? 'route' : ''}`}
            onClick={() => setStyle('builder')}
          >
            {t('mongo.codegenStyleBuilder')}
          </button>
          <button
            type="button"
            className={`btn sm ${style === 'raw' ? 'route' : ''}`}
            onClick={() => setStyle('raw')}
          >
            {t('mongo.codegenStyleRaw')}
          </button>
        </div>

        <label className="check-row" style={{ margin: 0, fontSize: 12 }}>
          <input
            type="checkbox"
            checked={includeImports}
            onChange={(e) => setIncludeImports(e.target.checked)}
          />
          <span>{t('mongo.codegenIncludeImports')}</span>
        </label>

        {result?.fallbackRaw && (
          <span className="tag warn">{t('mongo.codegenRawFallbackBadge')}</span>
        )}

        <div style={{ marginLeft: 'auto', display: 'inline-flex', gap: 6 }}>
          <button
            type="button"
            className="btn sm primary"
            disabled={!result?.code}
            onClick={() => result?.code && onCopy(result.code, t('mongo.codegenCopiedToast', { lang: activeLangMeta.label }))}
          >
            <Icon name="copy" size={12} />
            {t('mongo.codegenCopyBtn')}
          </button>
          <button
            type="button"
            className="btn sm"
            disabled={!result?.code}
            onClick={exportFile}
          >
            <Icon name="download" size={12} />
            {t('mongo.codegenExportBtn')}
          </button>
        </div>
      </div>

      {err && (
        <div className="notice warn" style={{ margin: '6px 12px 0' }}>
          <Icon name="warning" size={13} />
          <span>{err}</span>
        </div>
      )}

      {result?.typeMappings && result.typeMappings.length > 0 && (
        <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', padding: '6px 12px 0' }}>
          {result.typeMappings.map((m, idx) => (
            <span key={idx} className="tag">{m}</span>
          ))}
        </div>
      )}

      {result?.warnings && result.warnings.length > 0 && (
        <div className="notice" style={{ margin: '6px 12px 0', fontSize: 11.5 }}>
          <Icon name="info" size={13} />
          <span>{result.warnings.join(' · ')}</span>
        </div>
      )}

      <div
        style={{
          flex: 1,
          minHeight: 0,
          display: 'grid',
          gridTemplateColumns: 'minmax(240px, 0.85fr) minmax(320px, 1.15fr)',
          gap: 10,
          padding: 12,
        }}
      >
        <div className="card" style={{ display: 'flex', flexDirection: 'column', minHeight: 0, padding: 10 }}>
          <div style={{ fontSize: 11.5, fontWeight: 600, marginBottom: 6 }} className="muted">
            {t('mongo.codegenSourceTitle')}
          </div>
          <pre
            className="mono"
            style={{
              flex: 1,
              margin: 0,
              overflow: 'auto',
              fontSize: 12,
              lineHeight: 1.5,
              whiteSpace: 'pre-wrap',
            }}
          >
            {script.trim() || '// —'}
          </pre>
        </div>

        <div className="card" style={{ display: 'flex', flexDirection: 'column', minHeight: 0, padding: 10 }}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 6 }}>
            <span style={{ fontSize: 11.5, fontWeight: 600 }} className="muted">
              {t('mongo.codegenTitle')} · {activeLangMeta.label}
            </span>
            {busy && <span className="muted" style={{ fontSize: 11 }}>…</span>}
          </div>
          <pre
            className="mono"
            style={{
              flex: 1,
              margin: 0,
              overflow: 'auto',
              fontSize: 12,
              lineHeight: 1.5,
              whiteSpace: 'pre',
            }}
          >
            {result?.code || ''}
          </pre>
        </div>
      </div>
    </div>
  );
}
