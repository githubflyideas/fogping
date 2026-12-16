# Changelog

All notable changes to fogping are documented here. Releases before this
file was added are described on the GitHub Releases page.

## Unreleased

- `GET /api/summary`: every target's status (down, loss, jitter, ok, no data)
  and its dashboard numbers (p50, p95, jitter, loss, the worst round of each of
  the last 24 hours) in one call, worst first. `?window=` from 1m to 24h.
- Hourly buckets in `/api/series` now also carry `fog` (p10/p25/p50/p75/p90),
  `p95`, `jitter` and `max_loss`. Buckets rolled up by an older fogping keep
  only the numbers they had.
- Targets take an optional `group`, in the editor API and in target files.
- Every target has a `uid`, kept through export, import and a copied database.
  Target files carry it; on import it is kept unless the host already has it.
- `--public-only` refuses to probe private, loopback and other non-public
  addresses.
- Database schema 4. Upgrading is automatic and backs the database up first
  (`fogping.db.bak-v3`); fogping 1.6 cannot open a database once upgraded.

## 1.6.2 - 2026-12-14

- The web server now bounds slow connections with header and idle
  timeouts.
