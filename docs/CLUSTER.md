# Clusters

One fogping measures the network from where it stands. A cluster lets several
of them measure the same targets from several places: one host, the
**leader**, holds the target list, and the others, the **followers**, pull it
and probe it from where they are.

The coupling is loose on purpose:

- There is no election and no consensus. The leader is the leader because it
  was started with `--leader`.
- A follower that cannot reach the leader keeps probing what it last had. So
  does one that has been revoked.
- Each host keeps its own history in its own database. Followers also report
  their results to the leader (below), so one page can compare sites; the
  follower's own database stays the original.
- Every follower probes every target of the leader. There is no assignment of
  targets to nodes; a follower that should not probe one stops it locally.
- Web accounts are the leader's: they sync to the followers with the targets,
  so the same people sign in everywhere, and accounts are managed in one
  place — on the leader (see [Accounts](#accounts)).

## From the web UI

Signed in as an admin, a standalone host's **Settings → Cluster** offers both steps:

- **Make this host the leader.** It leads at once and at every later start
  (fogping writes a `cluster-leader` file in the data directory; delete it to
  stop leading).
- **Join an existing leader**: the leader's address, a join code made on the
  leader, and optionally a name. The host follows at once, as `--join` would.
  The page warns first: joining replaces this host's whole account table with
  the leader's (see [Accounts](#accounts)).

- **Leave the cluster** (follower): keep the synced targets as local ones, or
  stop them. Ask the leader's admin to revoke the node afterwards.
- **Stop leading** (leader chosen in the web UI): the host is standalone again;
  its followers keep probing what they last had. A leader started with
  `--leader` stops leading by dropping the flag.

The command-line way below does the same.

## Starting a leader

```sh
./fogping --leader user=admin passwd-file=/etc/fogping.pw
```

The leader is an ordinary fogping that also answers followers. An admin
account is what makes join codes, revokes nodes, changes targets and manages
the cluster's accounts.

### Making a join code

In the web UI: **Settings → Cluster → Make a join code**. The page shows the
code once, with the command to run on the host that joins.

A follower joins with a join code. Codes live only in the leader's memory: they
are shown once, never stored or logged, and a restart of the leader forgets the
ones not yet used. A code is valid for 15 minutes and one join by default; up
to 24 hours and 100 joins can be asked for.

The same with the API:

```sh
# sign in, then ask for a code good for 3 joins within an hour
curl -c jar -H 'Content-Type: application/json' \
     -d '{"user":"admin","pass":"…"}' https://leader.example.com:8518/api/login
curl -b jar -H 'Content-Type: application/json' -d '{"ttl_minutes":60,"uses":3}' \
     https://leader.example.com:8518/api/cluster/join-codes
# {"code":"q7v3…","expires_at":1700003600,"uses":3}
```

A join that is refused (a taken name, the node limit) does not spend a use.

## Joining

```sh
FOGPING_JOIN_CODE='q7v3…' ./fogping --join=https://leader.example.com:8518 --node-name=sh-01
```

- `--node-name` defaults to the host name. Names are unique among the live
  nodes of a cluster, at most 64 characters, and `self` is reserved.
- The code is read from `FOGPING_JOIN_CODE`, not from a flag, so it does not
  show in `ps` or shell history. fogping clears the variable once it has joined.
- The leader answers with a node token: 256 random bits. The follower writes it
  to `cluster.json` in its data directory, readable by its owner only (0600).
  The leader keeps only the token's SHA-256.
- Running the same command again is harmless: a host that already follows that
  leader starts as its follower without asking for a code. After the first
  join, plain `./fogping` is enough.
- A host follows one leader. Joining a second one is refused until the host
  leaves the first.

Use `https://` for a leader across networks you do not control: the node token,
the targets and the account password hashes travel in each request.
Followers never follow redirects, so a token is never sent to a host other
than the one in `cluster.json`.

**Joining replaces this host's accounts.** At the first sync the leader's
account table overwrites whatever web accounts this host had, whole — there
is no merge. The web UI warns before joining; the command line logs it. If
this host's accounts matter, note them down (or copy `data/users.json`)
before joining, and make sure the leader has the accounts people need.

## Synchronisation

A follower asks the leader for its configuration every minute, and at once
after a target is resumed. The leader keeps a revision number that changes only
when something a follower would copy changes: a target's uid, name, protocol,
address, port, pace, interval, options or group, or a target added or deleted.
The follower sends the revision it has as an ETag; an unchanged configuration
costs a `304` and nothing else.

Each answer carries the leader's local targets. A follower applies it in one
transaction, by uid:

- A target the follower has not seen is added, marked `synced`.
- A target it has is updated in place, history and all, renames included.
- A target the leader no longer has stops being probed. Its history stays.
- A target that fails the editor's validation is skipped, with the reason; the
  rest still apply.

Targets keep their uid through export, import and a copied database, so a
follower made from a copy of the leader's database takes the copied rows over
instead of starting their history again.

The leader's own `synced` targets, if it ever had any, are not passed on: a
leader serves only its local targets.

## Accounts

Web accounts (**Settings → Accounts**, stored in `data/users.json`) belong to
the cluster, not to each host:

- **The leader is the only authority.** Its `users.json` is the one table
  that is written. Account changes — add, role, password reset, delete, and
  changing your own password — are made on the leader, signed in as an
  admin there. The offline `./fogping reset-password USERNAME` likewise
  runs on the leader (with fogping stopped there); on a follower it
  refuses, since the synced table would be overwritten.
- **Followers hold a read-only replica.** The same configuration pull that
  brings the targets brings the leader's whole account table, with a version
  number that rises on every account change. The follower replaces its table
  whole — never a merge — and stores it as its `users.json`, marked synced.
  The same people then sign in on every node, admin or read-only as the
  leader has them, including while the leader is unreachable.
- **On a follower, account management is disabled.** The Accounts page shows
  the synced accounts with the controls disabled and a note naming the
  leader; the API refuses account changes with `403` and the same pointer.
  There is no first-admin bootstrap on a follower either.
- **Password hashes sync.** A follower must be able to sign people in while
  the leader is away, so the hashes (PBKDF2-HMAC-SHA256, never the
  passwords) travel in the pull and sit in every follower's `users.json`
  (mode 0600). Anyone who can read a follower's data directory, or hold a
  node token, has the hashes and can crack weak passwords offline at their
  leisure. Use strong passwords for cluster accounts, `https://` for the
  leader address, and treat every node's data directory as sensitive.
- **Command-line accounts do not sync.** `user=`/`passwd=` on a follower is
  that host's own admin login, untouched by sync — a good emergency login.
  It also shadows a synced account of the same name on that host. The
  leader's command-line accounts likewise stay on the leader: for people to
  sign in on followers, make them web accounts on the leader.
- **Sessions stay local.** Each host issues its own session cookies. When
  the leader changes a password or deletes an account, that person's
  sessions on a follower end at their next request *after the change has
  synced down* — up to a minute later, or longer while the leader is
  unreachable. Role changes likewise apply at the next sync. Plan for that
  window when removing someone: change it on the leader, and revoke the
  node or change its command-line login too if it cannot wait.
- **Leaving keeps the accounts.** A follower that leaves (web UI or
  `--leave=keep|stop`) keeps its replica as its own independent table:
  people keep signing in, and accounts can be managed there again. The
  leader's later changes no longer reach it.
- **Promotion continues the version.** A former follower made leader (leave,
  then **Make this host the leader**, or start it with `--leader`) leads with
  the table it has; the version number carries on from the leader's, so its
  followers can tell new from old. Nothing is reset.
- **Rejoining overwrites.** A host that joins a leader again — the same one
  or a different one — has its account table replaced whole by that
  leader's at the first sync, whatever it had made on its own meanwhile.
  The web UI warns before joining.

## Reporting results to the leader

Every 20 seconds a follower pushes its new probe rounds to the leader
(`POST /api/cluster/report`, node token), in batches of 200, draining a
backlog without waiting for the next tick. Each report also carries the
follower's complete active-target list, so it doubles as a heartbeat — an
idle follower stays "online" — and a target deleted or stopped on the
follower disappears from the leader's view of that site, history included.

Local targets report too, not only synced ones: their names, hosts and
rounds gather on the leader. That is the point of the Sites list, but know
it before adding a private target to a follower.

Details worth knowing:

- Rounds are marked reported in the follower's database, so same-second
  batches and late-flushed rounds are not skipped.
- If the leader is unreachable, rounds wait. After 6 hours the follower
  gives up on the oldest ones: the count is logged on the follower and
  carried in the next successful report, where the leader logs it too.
  Nothing is dropped silently.
- The leader validates every report (counts, field lengths, sent/recv,
  samples, timestamps). A round stamped in the future or older than a week
  is dropped on its own and logged; the rest of the batch still lands.
- On the leader, follower history is raw rounds only, kept for the same
  hot window as local raw rounds; long windows are bucketed from those.
  The anomalies page still shows this host only.
- Revoking a node deletes its reported targets and rounds on the leader.

In the leader's web UI, **Sites** in the sidebar expands (the + next to
it) into the site list; picking a site shows that site's dashboard charts
on the right directly. The sites table (status, version, target count)
stays at `#/sites`, and an "other nodes"
expansion on a chart that draws the same target from the other sites on a
shared axis. fogping still never alerts: site status is display only.

## Local targets on a follower

A follower's admin can add its own targets. They are marked `local`, and
synchronisation never reads, changes or removes them. They are probed and
charted like any other.

Names are unique on a host, so a leader's target can collide with a local one.
**The local target wins.** The leader's target is not probed on that follower,
and the clash is listed under `conflicts` in `GET /api/cluster` with the reason.
Renaming either side ends the conflict at the next synchronisation.

A synced target cannot be edited or deleted on a follower: the leader owns it.
To probe it differently from here, add a local target with the settings wanted
(under another name) and stop the synced one. On the Targets page, **Save as
local** fills the editor with a synced target's settings for that.

On a follower the Targets page shows each target's source (leader or this
host), the targets paused here, and the leader's targets not applied here with
the reason.

## Stopping a synced target

`POST /api/targets/{id}/stop` stops a synced target on this follower only. The
leader and the other followers go on probing it. A stopped target:

- stays stopped through every later configuration, even when the leader
  changes it;
- keeps its name: a local target cannot take it while it is stopped;
- is listed under `stopped` in `GET /api/cluster`.

`POST /api/targets/{id}/resume` brings it back in the leader's current version
(or not at all, if the leader dropped it meanwhile). A target the leader drops
while it is stopped here loses its stopped mark with the rest of its row.

## Nodes and limits

`GET /api/cluster` on the leader, and Settings → Cluster in the web UI, list
the nodes: when each joined and was last seen, the revision it has applied, its
version and address.
`DELETE /api/cluster/nodes/{id}` revokes one. A revoked node's token stops
working at once; the node keeps probing its last configuration, and reports
that the leader no longer accepts it.

A cluster runs up to **3 nodes, the leader included**, without registration,
and as many as the registration key states with one
([REGISTRATION.md](REGISTRATION.md)). A join past the limit is refused with a
message that says so. The limit is checked
only when a node joins: nodes already in the cluster are never stopped, and
revoking a node makes room for another.

## Leaving

```sh
./fogping --leave=keep    # synced targets become this host's local targets
./fogping --leave=stop    # synced targets stop being probed; history stays
```

Both remove `cluster.json` and exit. The leader is not told: ask its admin to
revoke the node. Run them while the follower's service is stopped. Either
way the synced accounts stay and become this host's own table (see
[Accounts](#accounts)).

## Security summary

| What | Where | Protection |
|---|---|---|
| Join code | Leader memory only | Shown once; SHA-256 keyed; expires; limited uses |
| Node token | Follower `cluster.json` | 256 random bits; file mode 0600 |
| Node token | Leader database | SHA-256 only |
| Wrong codes and tokens | Leader | Throttled per address; join, config and report throttles are separate |
| Account password hashes | Every node's `users.json` (0600); in the config pull | PBKDF2-HMAC-SHA256 only, never passwords; weak passwords are crackable from any node — use strong ones |
| Requests | Network | Use `https://` across untrusted networks; redirects are never followed |

## API

The routes are in [API.md](API.md#clusters) and
[openapi.yaml](openapi.yaml):

| Method | Path | Who |
|---|---|---|
| GET | /api/cluster | Anyone signed in: this host's role and status |
| POST | /api/cluster/join-codes | Leader, signed in as admin |
| DELETE | /api/cluster/nodes/{id} | Leader, signed in as admin |
| POST | /api/cluster/join | Follower, with a join code |
| GET | /api/cluster/config | Follower, with its node token |
| POST | /api/cluster/report | Follower, with its node token |
| GET | /api/sites | Anyone signed in: this host plus reporting followers |
| POST | /api/targets/{id}/stop | Follower, signed in as admin |
| POST | /api/targets/{id}/resume | Follower, signed in as admin |
