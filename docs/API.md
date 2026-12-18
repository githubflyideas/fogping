# HTTP API

fogping's web UI and the Zabbix template talk to fogping through this API. The
same rules hold in pingping and vrf-ping, so a client written for one reads the
others the same way.

The same API in machine-readable form: [openapi.yaml](openapi.yaml) (OpenAPI 3.1).
A test (`TestOpenAPIMatchesRoutes`) fails when it and the registered routes differ.

## Rules

These are enforced by tests (`api_test.go`): code that breaks one does not pass CI.

1. **Version.** This is API version 1. Every `/api/` response carries the header
   `API-Version: 1`. Within version 1, changes are only additive: new endpoints,
   new optional request fields, new response fields. Removing or renaming a field,
   or changing what it means, needs a new prefix `/api/v2/`, and `/api/` keeps
   answering as before.
2. **Methods.** Every endpoint names its methods. Reads are `GET`, creates
   `POST`, replacements `PUT`, deletions `DELETE`, actions `POST`. Any other
   method gets `405` with an `Allow` header.
3. **JSON in, JSON out.** A request with a body sends
   `Content-Type: application/json` (anything else gets `415`). Every response,
   errors included, is `application/json; charset=utf-8`, except the targets
   export, which is a JSON file sent as a download.
4. **One error shape.** Every error is
   `{"error": "<message for a person>", "code": "<code for a program>"}`.
   Programs branch on `code` (or the status); people read `error`. The codes:

   | Status | `code` |
   |---|---|
   | 400 | `bad_request` |
   | 401 | `unauthorized` |
   | 403 | `forbidden` |
   | 404 | `not_found` |
   | 405 | `method_not_allowed` |
   | 409 | `conflict` |
   | 413 | `too_large` |
   | 415 | `unsupported_media_type` |
   | 429 | `rate_limited` (with `Retry-After`) |
   | 500 | `internal` |
   | 503 | `unavailable` |

   An unknown path under `/api/` is a `404` in the same shape.
5. **Names.** JSON keys are `snake_case`, in requests and responses. Times are
   Unix seconds; a duration or size says its unit in its name (`interval_sec`,
   `window_sec`, `retention_days`); a percentage ends in `_pct`. The one
   exception is the compact sample format of `/api/series` (below), which predates
   these rules and is kept for compatibility.
6. **Authentication.** The web UI signs in with `POST /api/login` and then sends
   the `fogping_session` cookie. Machine clients use a bearer token
   (`Authorization: Bearer …`) where an endpoint says so. The `/api/stats` token is read-only by
   design: it can read statistics and nothing else, and there are no write
   tokens. Every write needs a signed-in session. A missing or bad
   credential is `401`. Writes also refuse a cross-origin browser request (`403`).
7. **Documented.** Every endpoint is listed below. A test compares this table with
   the routes the code registers, both ways.

## Endpoints

| Method | Path | Auth | What it does |
|---|---|---|---|
| POST | /api/login | none | Sign in. Body `{"user": "…", "pass": "…"}`; sets the session cookie. Repeated failures from one address get `429`. |
| POST | /api/logout | none | Sign out: the session ends on the server too. Safe to call without one. |
| GET | /api/version | none / session | `{"version"}` for everyone; with a session (or no login configured) also `retention_days`, `hot_days`, `editable`. |
| GET | /api/probe-types | session | The probe types this fogping can run, in display order: `[{"type", "label", "uses_port", "options"}]`; `options` are the type's own settings ([spec](OPTIONS.md)). The UI builds its type filter and form from it. |
| GET | /api/targets | session | Every target with its last-hour and last-day summary. |
| POST | /api/targets | session, `--edit` | Create a target. Unknown fields are refused. Body fields: `name`, `type`, `host`, `port`, `pace`, `interval_sec`, `options` (an object; keys per [the type's spec](OPTIONS.md)), and `group` (optional dashboard group, at most 64 characters). Every target gets a `uid` from the server. |
| PUT | /api/targets/{id} | session, `--edit` | Replace a target. On a cluster follower only local targets can be replaced; a synced one gets `409`. |
| DELETE | /api/targets/{id} | session, `--edit` | Delete a target (its history is kept). On a follower a synced target is stopped instead (`409` here). |
| POST | /api/targets/{id}/stop | session, `--edit` | Follower: stop a synced target on this host only. Syncs leave it stopped. |
| POST | /api/targets/{id}/resume | session, `--edit` | Follower: resume a stopped synced target; it comes back with the next sync, as the leader has it now. |
| GET | /api/targets/export | session | The target list as a `netping-targets` file ([format](targets-format.md)). |
| POST | /api/targets/import | session, `--edit` | Import a `netping-targets` file. `?dry_run=1` reports without applying. |
| GET | /api/series | session | Rounds for one target: `?target=NAME`, optional `?node=ID`, and either `?minutes=N` or `?from=&to=` (Unix seconds; a value that is not a number, or `from` after `to`, is a `400`). |
| GET | /api/series/peers | session | Series for one target UID across every other site: `?uid=UID`, optional `?node=ID` (excluded current site), and either `?minutes=N` or `?from=&to=`. |
| GET | /api/sites | session | Local host plus reporting followers (standalone returns only this host). |
| GET | /api/summary | session | Every target's status and dashboard row in one call, worst first: `?window=4h` (1m to 24h), optional `?node=ID` for a reporting follower. See below. |
| GET | /api/cluster | session | This node's role (`standalone`, `leader`, `follower`) and, per role, the nodes or the sync status. See "Clusters" below. |
| POST | /api/cluster/leader | session, `--edit` | Standalone host: become the cluster leader, now and at every later start (a `cluster-leader` file in the data directory). `409` when already in a cluster. |
| POST | /api/cluster/follow | session, `--edit` | Standalone host: join a leader. Body `{"leader": "https://leader:8518", "code": "…", "node_name": "…"}` (`node_name` optional, default the host name). Starts following at once; `409` when already in a cluster. |
| POST | /api/cluster/leave | session, `--edit` | Become standalone again, now and at the next start. A follower leaves its leader; body (optional) `{"synced": "keep"}` keeps its synced targets as local ones, `"stop"` stops them (history kept). A leader stops leading; its followers keep probing what they last had. `409` when standalone, or for a leader started with `--leader`. |
| POST | /api/cluster/join-codes | session, `--edit` | Leader: make a join code. Body (optional) `{"ttl_minutes": 15, "uses": 1}`. |
| POST | /api/cluster/join | join code | Leader: admit a follower. Body `{"code", "node_name"}`; returns the node's token once. `fogping --join` calls it. |
| GET | /api/cluster/config | node token | Leader: the configuration a follower pulls, with an `ETag` (`304` when unchanged). |
| POST | /api/cluster/report | node token | Leader: accept a follower report — complete active-target snapshot (heartbeat, deletion propagation) plus up to 200 rounds. Needs `Content-Type: application/json`; a body over 2 MiB is a `413`. Validated; future/ancient/unknown rounds drop individually. |
| DELETE | /api/cluster/nodes/{id} | session, `--edit` | Leader: revoke a follower. It keeps probing its last configuration. |
| GET | /api/registration | session | Registration state and the cluster node limit. See [REGISTRATION.md](REGISTRATION.md). |
| PUT | /api/registration | session, `--edit` | Install a registration key. Body `{"key": "FPK1.…"}`. |
| DELETE | /api/registration | session, `--edit` | Remove the installed key. Nodes already in a cluster keep running. |
| GET | /api/branding | session | The custom header and footer, plain text, and `logo`: a tag that changes with the custom logo, empty for none. All empty while not registered. |
| PUT | /api/branding | session, `--edit`, registered | Set the header and footer. Body `{"header": "…", "footer": "…"}`, one line each, at most 120 and 240 characters. |
| GET | /api/branding/logo | session | The custom logo image; 404 when none is set or while not registered. |
| PUT | /api/branding/logo | session, `--edit`, registered | Set the logo. The body is the image itself: PNG, JPEG or GIF, at most 256 KB and 2048 pixels a side. |
| DELETE | /api/branding/logo | session, `--edit` | Remove the custom logo; the FOGPING wordmark returns. |
| GET | /api/stats | bearer token | Per-target summary of the last 5 minutes, for Zabbix. Exists only with `--zabbix` ([template](../zabbix/template_fogping/7.0/README.md)). |

"session" means: a signed-in session when fogping was started with a login,
anyone otherwise.

## `/api/series` format

```json
{"tier": "raw", "rounds": [{"t": 1700000000, "s": 20, "r": 19, "ms": [12.1, 12.4], "b": true, "z": 3.8}]}
{"tier": "hourly", "buckets": [{"t": 1700000000, "q": [10.2, 12.0, 14.1, 19.5, 30.0], "loss": 1.5, "n": 60, "bursts": 1}]}
```

Up to a day the answer is `raw`: one entry per round — `t` time (Unix seconds),
`s` packets sent, `r` received, `ms` every reply's round-trip time in
milliseconds, `b` true when the round was flagged as a loss burst, `z` the robust
z-score behind that flag. Longer windows are `hourly`: one bucket per hour —
`q` min/p50/p90/p99/max in ms (absent when every packet was lost), `loss`
percent of packets lost, `n` rounds in the bucket, `bursts` flagged rounds.
Since 1.7 a bucket also has `fog` (p10/p25/p50/p75/p90 in ms, the fog chart's
bands), `p95`, `jitter` (mean, ms) and `max_loss` (the worst single round's
loss, percent). Buckets rolled up by an older fogping do not have them.

A round that could not be measured at all (DNS failed, no ICMP socket) has `s: 0`
and `e` set to the reason. It is not loss: it is left out of every statistic, and
`/api/targets` and `/api/stats` count such rounds apart as `probe_errors`.

## `/api/summary`

```json
{"window": 14400, "counts": {"loss": 1, "ok": 31},
 "targets": [{"id": 3, "uid": "9f…", "name": "tokyo-ix-01", "group": "ix", "type": "icmp",
              "addr": "203.0.113.14", "status": "loss", "p50": 57.9, "p95": 88.4,
              "jitter": 12.6, "loss_pct": 6.2, "bursts": 2, "rounds": 240,
              "hours": [0, 0, null, 3.5]}]}
```

`status` says whether the link is bad now, from the last few rounds whatever the
window:

| `status` | Meaning |
|---|---|
| `down` | The latest measured round got no reply. |
| `loss` | Each of the last 3 measured rounds lost packets. |
| `jitter` | Latency (p95) or jitter of the last 3 rounds is far above the target's own last 4 hours (robust z-score 3.5, and at least 1 ms). |
| `ok` | None of the above. |
| `nodata` | Nothing measured yet, or every recent round failed to probe (`probe_error` says why). |

Targets come worst first: by status in that order, then loss, then p95. `p50`,
`p95`, `jitter` (ms) and `loss_pct` cover the window and are `null` when it holds
no measured round. `hours` is the last 24 clock hours, oldest first and the
current hour last: the worst single round's loss in percent, `null` for an hour
with nothing measured.

## Clusters

Leader-only endpoints under `/api/cluster/` (such as `/config`, `/report`,
`/join`, `/join-codes`, and `/nodes/{id}`) answer `404` when this host is not a
cluster leader. Role-transition endpoints (`POST /api/cluster/leader`,
`/follow`, `/leave`) answer `409` when called in the wrong role. How clusters work:
[CLUSTER.md](CLUSTER.md).

`GET /api/cluster` on a leader:

```json
{"role": "leader", "leader_flag": true, "revision": 42, "node_limit": 3,
 "nodes": [{"id": 1, "name": "sh-01", "created": 1700000000, "last_seen": 1700000600,
            "applied_revision": 42, "version": "1.7.0", "addr": "198.51.100.4:51234", "revoked": false}]}
```

On a follower:

```json
{"role": "follower", "leader": "https://leader.example.com", "node_name": "sh-01", "node_id": 1,
 "status": {"applied_revision": 42, "last_sync": 1700000600, "last_attempt": 1700000600,
            "conflicts": [{"uid": "…", "name": "dns", "kind": "local", "reason": "a local target here has this name"}],
            "skipped": []},
 "stopped": [{"id": 7, "uid": "…", "name": "cdn-tokyo"}]}
```

`GET /api/targets` gives every target an `origin`: `local` (added on this host)
or `synced` (from the leader).

