# TableFold Documentation Index

| Document | Contents | Applicable Phase |
| :--- | :--- | :--- |
| [architecture.md](./architecture.md) | Initial architecture and core design decisions: 60K-table metadata, shard folding, safe SQL generation, capacity snapshots | Phase 1–4 |
| [implementation-design.md](./implementation-design.md) | UI review and full-stack implementation: API contracts, safety guardrails, phased acceptance criteria | Phase 1–4 |
| [sharding-rules.md](./sharding-rules.md) | Sharding rule pack v2: YAML specification, routing strategies, fan-out aggregation | Phase 2+ |
| [dba-multi-engine-design.md](./dba-multi-engine-design.md) | Multi-engine DBA evolution **master design** (MySQL / PostgreSQL / SQLite / MongoDB; see `dba/14-redis.md` for Phase 10 Redis) | Phase 5–10 |
| [dba/](./dba/README.md) | Multi-engine DBA **logic volumes** (including [14-redis.md](./dba/14-redis.md)): data collection, algorithms, outputs, guardrails, and degradation | Phase 5–10 |
| [i18n/](./i18n/README.md) | Multi-language (i18n) full-stack architecture, glossary, and phased rollout design (`en` default / `zh-CN`) | i18n Phase 1–4 |
| [tablefold-full-ui-design.html](./ui/tablefold-full-ui-design.html) | Full UI visual canvas (offline viewable, **37 artboards** total: `W01–W10` + `D01–D27`) | Phase 1–9 |
| [ui/tablefold.pen](../ui/tablefold.pen) | UI v2 &amp; Redis Master Design Canvas (Pencil design file, **10 artboards** `S01–S10` in Dark &amp; Light themes) | Phase 10 |

Recommended reading order: Master Design (`dba-multi-engine-design.md`) → `dba/README.md` → Target Engine Volume → `dba/40-ui-pages.md` alongside the visual mockups.
