# fogping Guide

[← Back to the README](../README.md)

## Contents

- [Docker](#docker)
- [Requirements](#requirements)
- [Install](#install)
- [Allow ICMP (ping) without root](#allow-icmp-ping-without-root)
- [First start](#first-start)
- [Common commands](#common-commands)
- [Accounts](#accounts)
- [Managing targets](#managing-targets)
- [Probe plugins](#probe-plugins)
- [Run as a systemd service](#run-as-a-systemd-service)
- [Behind a reverse proxy](#behind-a-reverse-proxy)
- [Data, retention and backup](#data-retention-and-backup)
- [Reading the chart](#reading-the-chart)
- [Upgrading](#upgrading)
- [Troubleshooting](#troubleshooting)
- [Build from source](#build-from-source)
- [Design notes](#design-notes)

## Docker

There is no published image to pull: the one on Docker Hub is no longer updated
(it stays at fogping 1.5.1) and should not be used. Build the image from the
current source instead; it runs on linux/amd64, arm64 and arm/v7 (Raspberry Pi,
NAS, RouterOS). Data lives in `/data`.

```bash
docker build -t fogping https://github.com/githubflyideas/fogping.git#main

# first run: just start it — a demo target is already there, so the first
# graph appears within a minute (no login yet)
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping

# give it a login and add your own targets in the web UI
# (pick your own password — change-me is only an example):
docker rm -f fogping
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping user=admin passwd=change-me
```
Everything after the image name is passed to fogping as-is (`--days=30`,
`user=` / `passwd=`). Where you can set environment variables but not a command
(Docker Desktop, NAS container managers, RouterOS), use these instead:

| Variable | Same as |
|---|---|
| `FOGPING_USER=admin` / `FOGPING_PASSWD=change-me` | `user=admin passwd=change-me` (comma-separated for several) |
| `FOGPING_PASSWD_FILE=/run/secrets/fogping` | `passwd-file=...` — one password per line; works with Docker secrets |
| `FOGPING_DAYS=30` | `--days=30` (default and maximum 93) |
| `FOGPING_ZABBIX=1` + `FOGPING_ZABBIX_TOKEN=...` | `--zabbix` (optional Zabbix stats, see below) |

A signed-in admin can always change targets; there is no separate editing
switch to restart with. For people who only look, make them a read-only
account under **Settings → Accounts** (see [Accounts](#accounts)).
PING targets work without
extra capabilities on Docker 20.10+; `--user` keeps the mounted directory writable by you.

The image carries the five official probe plugins and loads them by
default, like the release package — with one difference: only the
compiled LDAP and traceroute plugins work in the image. DNS, SMTP and
SSH are scripts and the image has no python3, ruby or bash, so
Settings → Plugins marks them "missing runtime" and their types are not
offered. `--no-probes` (after the image name) turns plugins off. To use
your own plugins, put a `probes/` directory of your own in the data
volume; it replaces the image's, under the same rules.


## Requirements

- Linux on x86-64. The release binary is statically linked, so the distribution
  and its glibc version do not matter.
- For PING targets: permission to send ICMP (see [below](#allow-icmp-ping-without-root)).
  TCP targets need no special permission.
- TCP port 8518 reachable from your browser — or `--localhost` plus a reverse proxy.
  The port is fixed at 8518.
- Nothing else for the built-in types: no database server, no web server.
  The bundled DNS, SMTP and SSH plugins are scripts and need Python 3.6+ (3.15 recommended), Ruby 2.5+ (4.0 recommended) and Bash 5.0+ (5.3 recommended, with GNU coreutils);
  without them those three types are simply not offered.

## Install

```bash
sudo mkdir -p /opt/fogping && sudo chown "$USER": /opt/fogping && cd /opt/fogping
wget https://github.com/githubflyideas/fogping/releases/download/v1.9.21/fogping-v1.9.21-linux-amd64.tar.gz
wget https://github.com/githubflyideas/fogping/releases/download/v1.9.21/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS     # expect: fogping-v1.9.21-linux-amd64.tar.gz: OK
tar --no-same-owner -xzf fogping-v1.9.21-linux-amd64.tar.gz
./fogping --version
```

The tarball is one package: `fogping`, `LICENSE`, and `probes/` with the five
official probe plugins prebuilt, loaded by default (`--no-probes` turns them
off; see [Probe plugins](#probe-plugins)). Everything fogping writes goes
into one directory it creates where you start it: `data/` — so the start
directory must be writable by the user fogping runs as.
(The systemd section below hands it to a dedicated user.)

## Allow ICMP (ping) without root

fogping first tries an unprivileged ICMP socket and falls back to a raw socket.
Either one needs a permission. Pick one:

**A. Unprivileged ICMP (recommended).** Many distributions already enable it; check:

```bash
sysctl net.ipv4.ping_group_range
# "0 2147483647" -> already allowed for everyone, nothing to do
# "1 0"          -> disabled; enable it permanently:
echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/99-fogping.conf
sudo sysctl --system
```

**B. Give the binary `cap_net_raw`.** Repeat after every upgrade, because a new
binary does not inherit the capability:

```bash
sudo setcap cap_net_raw+ep /opt/fogping/fogping
```

**C. Run as root.** Works, but not needed.

Without any of these, PING targets show 100% loss and every round logs
`cannot open an ICMP socket (needs net.ipv4.ping_group_range or cap_net_raw, see README)`.

## First start

Always start fogping from its install directory: `data/` is relative to the
current working directory.

```bash
cd /opt/fogping
./fogping user=admin passwd=change-me
```

On a brand-new install it creates `data/fogping.db`, adds the demo target and
starts probing. The log looks like this:

```
new database — seeded a demo target (www.google.com)
[Demo] probing www.google.com
fogping X.Y.Z up · 1 targets · targets editable in the web UI · listening on 0.0.0.0:8518 · data in ./data · 93-day retention
➜  open http://localhost:8518 for the smoke graph
web login enabled for 1 user(s)
```

Open `http://<server>:8518` and log in. The first round is sent immediately;
after that every target is probed on its own schedule
(see [pace](#pace-and-interval)). Stop with Ctrl-C — pending data is flushed
before exit.

## Common commands

Everything below is also printed by `./fogping --help`, ready to copy.

Try it out — the web UI is open to anyone who can reach port 8518 on any of the
host's addresses:

```bash
./fogping
```

A password given as `passwd=` is visible to every account on the host in `ps`
and stays in shell history; fogping warns when it sees one. Prefer the
environment (`FOGPING_PASSWD='change-me' ./fogping user=admin`) or a file
readable only by fogping (`passwd-file=/etc/fogping.pw`, one password per line,
`chmod 600`). The Docker variables below are read by fogping itself and never
become arguments.

Require a login (recommended). Logins last 7 days; sessions live in memory, so a
restart logs everyone out, and signing out ends the session on the server too.
After 5 wrong passwords from one address that address is locked out for 30 s,
doubling with every further miss up to 15 min (even the right password is
refused while the lock holds); a successful login clears the count. With a login
configured, `/api/version` tells anonymous callers the version and nothing else:

```bash
./fogping user=admin passwd=change-me
```

Several users — names and passwords are comma-separated and paired by position
(`alice` logs in with `alice-pw`, `bob` with `bob-pw`):

```bash
./fogping user=alice,bob passwd=alice-pw,bob-pw
```

Add, edit or delete targets: sign in as an admin and change them in the web
UI. No restart, and no separate editing switch — the account's role decides:

- **admin** accounts can change targets, accounts, cluster and registration;
- **read-only** accounts can look at everything and change nothing. Give
  those to everyone who only watches, instead of sharing the admin login.
  The read-only role comes with a [registration key](REGISTRATION.md);
  admin accounts are free and unlimited;
- with **no login at all** and no `--localhost`, the UI is read-only for
  everyone who can reach the port — and they can all see the charts, so set
  a login before sharing the address;
- with `--localhost` and no login, whoever can reach fogping through the
  proxy in front of it can change targets, so the proxy must handle access.

Read-only comes from the account, not the start line.

The dashboard ranges run 5m, 15m, 30m, 1h, 3h, 6h, 12h, 24h, 3d, 7d, 14d,
30d, 60d and 90d, and the search window next to them looks at any past
window of at most 7 days in one query. Raw samples are kept for 2 days;
hourly summaries for the whole history, so long ranges and older search
windows draw the hourly shape. History is kept for 93 days by default, which
is also the maximum. Keep less with `--days` (the UI hides range buttons
longer than the history). The UI opens in English whatever the system
language; pick another language in the menu and it is remembered. A value above 93 is refused at startup with `--days max is 93`:

```bash
./fogping --days=30 user=admin passwd=change-me
```

Run in the background with a log file, and stop it again (for a proper service,
see [systemd](#run-as-a-systemd-service)):

```bash
nohup ./fogping user=admin passwd=change-me >> fogping.log 2>&1 &
pkill -x fogping
```

Listen on `127.0.0.1:8518` only, when a reverse proxy in front handles access
(see [reverse proxy](#behind-a-reverse-proxy)):

```bash
./fogping --localhost --allow-host=fogping.example.com
```

`--allow-host` names the address the proxy serves; it is needed only without a
login.

Print the version:

```bash
./fogping --version
```

Arguments can come in any order, and the port is always 8518. Quote passwords
that contain shell characters: `passwd='p@ss;word'`.

Anything on the command line — including the password — is visible to other
local users (`ps`, `systemctl show`). If that matters on your host, use
`--localhost` and `--allow-host` behind a proxy that handles authentication.

## Accounts

There are two kinds of login, and they can be used together:

- **Command-line accounts** — `user=admin passwd=...` (or the environment /
  `passwd-file=` forms). They exist only in the start line, are always
  admins, and are never stored. To change one, restart with a new password.
- **Web accounts** — made under **Settings → Accounts** and stored in
  `data/users.json` (mode 0600, password hashes only — PBKDF2-HMAC-SHA256,
  never the passwords). Each is an **admin** or **read-only**. An admin can
  add accounts, change roles, reset passwords and delete accounts; the last
  admin cannot be deleted or demoted, and nobody can delete their own
  account. Everyone can change their own password there, which signs their
  other sessions out.

The first web account: with no login configured yet, open fogping **from the
machine it runs on** (`http://localhost:8518`) and create the first admin
under **Settings → Accounts**. That bootstrap is accepted only from this
machine itself — a loopback connection and a local address — never from the
network, so a fresh install cannot be claimed by whoever finds the port
first. From then on a login is required. (Behind a reverse proxy, create the
first admin before putting the proxy in front, or sign in once with a
`user=`/`passwd=` start line and make the web accounts from there.)

Forgot a web account's password, and no other admin can reset it? Stop
fogping, then from the install directory run:

```bash
./fogping reset-password USERNAME
```

Type the new password twice (it is not echoed), then start fogping again
and sign in with it. The command edits `data/users.json` directly, so
fogping must be stopped while it runs — a running server holds the
account table in memory. In a cluster, run it on the leader; a
follower's synced copy is refused, because the leader's table would
overwrite it on the next sync.

In a [cluster](CLUSTER.md), web accounts are managed on the **leader** and
sync to the followers, where the same people sign in and account changes are
refused with a pointer to the leader. Command-line accounts are not synced:
each host keeps its own, which makes one a good emergency login on a
follower. Back up `data/users.json` with the rest of `data/`.

## Managing targets

Targets are stored in the SQLite database and changed in one place only: the
web UI, by a signed-in admin (or from `--localhost` with no login). There is
no config file and no list file. A read-only account, and a no-login
deployment that is not bound to localhost, cannot change a target — not in
the UI, not through the API.

### In the web UI

1. Start with a login and sign in as an admin: `./fogping user=admin passwd=change-me`
2. Click **✎ targets** in the top right.
3. Fill in the form and press **+ add**. For example:

   - PING, host `1.1.1.1`, name `Cloudflare`, pace `fast` — pinged every 15 s,
     30 packets per round.
   - TCP, host `api.example.com`, port `443` — measures how long a TCP connect
     takes; shown as `api.example.com:443` since no name was given.
   - PING, host `10.0.0.1`, name `Gateway`, interval `10` — every 10 s, overriding
     the pace.

   PING targets are IPv4; hostnames are resolved every round. The name is what the
   chart buttons show: optional, up to 64 characters, unique.

4. **edit** changes a target in place; **delete** stops probing it.

Changes take effect immediately, without a restart. To share the page
read-only, give viewers a read-only account — do not share the admin login.

- **Deleting keeps history.** The data stays until retention ages it out. Adding a
  target with the same name again brings its history back.
- **Renaming keeps history.** Renaming onto the name of a deleted target is refused,
  so two histories are never merged by accident.

### Pace and interval

| Pace | Probed every | Packets per round |
|---|---|---|
| `fast` | 15 s | 30 |
| `normal` | 60 s | 20 |
| `slow` | 300 s | 20 |

Packets in a round are sent 50 ms apart; replies later than 1 s count as lost.
A custom interval changes how often a round runs, not how many packets it sends.

### Export and import

The target editor (admins) has **⇩ export** and **⇧ import…** buttons. On a
read-only view an **⇩ targets** button in the header still exports.

- **Export** downloads the active targets as `fogping-targets-YYYYMMDD.json`
  (`GET /api/targets/export`): name, type, host, port, pace and interval only — no
  ids, history, logins or settings. It needs the same access as viewing the
  targets: a login when `user=` is set, otherwise none.
- **Import** reads such a file (pick it, or drop it on the panel) and first shows
  a preview: rows to add, rows skipped because the name already exists (or repeats
  in the file), and invalid rows with the reason. **Import N targets** applies the
  valid rows in one transaction — all of them or none. It only ever adds: existing
  targets are not changed or removed. A row named like a *deleted* target brings
  that target back with its history, exactly as re-adding it by hand does, and the
  preview says so. Import needs an admin account (or `--localhost` with no
  login) and is refused from another site.
- The file format is shared with [pingping](https://github.com/githubflyideas/pingping),
  so lists move between the two in both directions.

```json
{
  "format": "netping-targets",
  "version": 1,
  "name": "Japan top 3",
  "targets": [
    {"name": "Google JP", "type": "tcp", "host": "www.google.co.jp", "port": 443, "pace": "normal"},
    {"name": "Gateway", "type": "ping", "host": "10.0.0.1", "pace": "fast", "interval": 10}
  ]
}
```

`type` is `ping` or `tcp` (`icmp` is accepted), `port` is for tcp only, `pace` is
`fast` / `normal` / `slow` (default `normal`), `interval` (seconds, 1-86400) is
optional. Files are limited to 1 MB and 500 targets. Full spec:
[targets-format.md](targets-format.md) · JSON Schema:
[targets.schema.json](targets.schema.json).

> Importing makes this host probe every address in the file. Read the preview,
> and only import lists you trust.

## Probe plugins

PING, TCP and HTTP are built in. DNS, LDAP, SMTP, SSH and traceroute are
plugins: small programs fogping runs once per round. The release package
ships all five in `probes/` next to the binary, prebuilt, and fogping
loads them by default — from wherever you start it (a `probes/` in the
working directory is only the fallback; Settings → Plugins and the log
show the absolute directory in use). Unpack, run, and the five types are
in the target editor; each form comes
from the plugin's manifest. Settings → Plugins lists the five with their
state: loaded, missing its runtime, refused (with the reason), installed
but not enabled, or not installed.

The DNS, SMTP and SSH plugins are scripts and need Python 3.6+ (3.15 recommended), Ruby 2.5+ (4.0 recommended) and Bash 5.0+ (5.3 recommended, with GNU coreutils) on the machine.
When one is missing, that plugin is marked "missing runtime"; when it is
too old, "runtime too old" with the versions; either way its type is not
offered. Install or upgrade with the system package manager (for example
`apt install python3 ruby bash`) and restart fogping; LDAP and traceroute are compiled
and need nothing. In the Docker image only the compiled two work — the
image has no python3, ruby or bash, so the script three show as missing
their runtime there.

A plugin runs with fogping's own privileges, and by default fogping
executes the code in `probes/`. It refuses a `probes/` directory, plugin
directory or `probe` file that group or others can write to, or that
another account owns. Put only plugins you trust there. To run with the
built-in types only:

```sh
./fogping --no-probes
```

Your own plugin goes in the same `probes/` directory under exactly the
same rules — no special channel, and no one-click install in the web
page. Writing your own: [plugins/README.md](../plugins/README.md) and
[PROBE-PROTOCOL.md](PROBE-PROTOCOL.md). From source,
`plugins/install.sh all` still installs the official five into
`./probes/` (the working-directory fallback).

## Run as a systemd service

Create a dedicated user and hand it the install directory:

```bash
sudo useradd --system --home-dir /opt/fogping --shell /usr/sbin/nologin fogping
sudo chown -R fogping: /opt/fogping
```

`/etc/systemd/system/fogping.service`:

```ini
[Unit]
Description=fogping link-quality probe
After=network-online.target
Wants=network-online.target

[Service]
User=fogping
WorkingDirectory=/opt/fogping
ExecStart=/opt/fogping/fogping user=admin passwd=change-me
# Only if you chose option B for ICMP and not ping_group_range:
# AmbientCapabilities=CAP_NET_RAW
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
```

```bash
sudo chmod 600 /etc/systemd/system/fogping.service   # it contains the password
sudo systemctl daemon-reload
sudo systemctl enable --now fogping
journalctl -u fogping -f                             # watch the log
```

Targets are edited in the web UI of the running service, signed in as an
admin — no stop, no special start line.

If you are not using a reverse proxy, open the port:
`sudo ufw allow 8518/tcp` or `sudo firewall-cmd --add-port=8518/tcp --permanent && sudo firewall-cmd --reload`.

## Behind a reverse proxy

Run fogping with `--localhost` and let the proxy provide TLS. Tell fogping the
name the proxy serves with `--allow-host`:

```sh
./fogping --localhost --allow-host=fogping.example.com     # or FOGPING_ALLOW_HOST=...
```

Without a login, fogping answers only at `localhost`, an IP address or a name given
with `--allow-host` (comma-separated, no port). That stops DNS rebinding: a web page
on someone else's domain that points its name at your fogping is refused, because
its name is not on your list. If you forget the flag, the page shows the exact line
to add. With a login (`user=`/`passwd=`) every name works and `--allow-host` is not
needed; a login on the proxy alone does not replace it.

Caddy:

```
fogping.example.com {
    reverse_proxy 127.0.0.1:8518
}
```

nginx:

```nginx
location / {
    proxy_pass http://127.0.0.1:8518;
    proxy_set_header Host $host;   # required for saving targets, see below
}
```

The target editor refuses requests whose `Origin` does not match the `Host` they
arrive with (cross-site request protection). Caddy passes the original `Host`
through by default; nginx does not unless you set `proxy_set_header Host $host`.
Without it, saving a target fails with `cross-origin request refused`.

**Tell clients apart.** Behind a proxy every request comes from the proxy's own
address, so fogping's login limit (five wrong passwords, then a lock that grows to
15 minutes) would count all visitors as one: a single guesser could lock everyone
out. Name the proxy and fogping reads the real client address from
`X-Forwarded-For`, counting from the right, and only when the request comes from a
proxy you named:

```sh
./fogping --localhost --trusted-proxy 127.0.0.1 …     # or FOGPING_TRUSTED_PROXY=127.0.0.1
```

`--trusted-proxy` takes addresses or CIDR ranges, comma-separated. Leave it out and
the header is never read. The proxy must set or append `X-Forwarded-For` (Caddy and
nginx's `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for` do). When the
proxy also sends `X-Forwarded-Proto: https`, the session cookie is marked `Secure` and responses carry `Strict-Transport-Security`.

## Data, retention and backup

Everything lives in `data/fogping.db` (plus `-wal` and `-shm` files while it runs):
targets, raw rounds and hourly buckets. Web accounts live beside it in
`data/users.json`; a cluster follower also has `data/cluster.json`. Back up
the whole `data/` directory and all of it comes along.

| Tier | What | Kept | Used for views |
|---|---|---|---|
| Raw | every sample of every round | 2 days | up to 1 day |
| Hourly | per hour: min / p50 / p90 / p99 / max, loss, bursts | `--days` (93, max 93) | over 1 day, and short windows older than the raw tier |

Hourly buckets are computed in-process: on start for everything raw still holds,
then every 5 minutes. Old data is removed every night at 00:05 local time, and the
file is compacted when there is free space to hand back. There is nothing to cron.

Size, roughly: ~0.35 MB per `normal` target and ~2 MB per `fast` target for the
two days of raw samples, plus ~1.8 KB per target per day of hourly history
(~170 KB per target for the full 93 days). The raw tier dominates: 200 `normal`
targets come to about 105 MB, 200 `fast` targets to about 430 MB.

Upgrading from a version that kept more than 93 days: hourly rows older than the
new retention are deleted by the next nightly clean-up (00:05). Back up `data/`
first if you want to keep them.

Backup — while running, with the `sqlite3` tool:

```bash
sqlite3 /opt/fogping/data/fogping.db ".backup /backup/fogping-$(date +%F).db"
```

or stop the service and copy the whole `data/` directory. Do not copy
`fogping.db` alone while fogping is running.

To start over from scratch: stop fogping and delete `data/`.

## Reading the chart

- **Line** — the median RTT. **Smoke** — the spread around it: on views up to
  1 day every individual sample, beyond that each hour's min/p50/p90/p99/max.
  Tight smoke is a steady link; tall smoke is jitter.
- **Red bars** — packet loss (right axis, %).
- **◆** — a loss burst: loss far above the target's own recent baseline
  (robust z-score ≥ 3.5). There are no thresholds to configure.
- **P50 / P90 / P99** under the chart are computed from all samples in the window.
  On views of 3 days and longer they are marked `≈`: exact window percentiles
  cannot be rebuilt from hourly ones, so these are the typical hour's values.
- **Compare** — the COMPARE menu overlays an earlier period's median as a dashed
  line: *Previous period* (the window just before this one), *Yesterday, same
  time* or *Last week, same time*. Hover shows the compare value and the Δ%.
  A choice is greyed out ("Beyond retention") when that period is older than the
  93-day history, so 60d and longer windows cannot compare with the previous period.
  When the period has no data yet the legend says so; a compare line far above
  the main chart is clipped at the top with its peak shown (`↑ N ms`).
- For an exact range, fill in the two date fields and press **Go**;
  **✕ selection** returns to the preset windows.

## Upgrading

```bash
cd /opt/fogping
sudo systemctl stop fogping
sudo cp -a data data.bak                 # optional, lets you roll back
sudo wget https://github.com/githubflyideas/fogping/releases/download/vX.Y.Z/fogping-vX.Y.Z-linux-amd64.tar.gz
sudo tar --no-same-owner -xzf fogping-vX.Y.Z-linux-amd64.tar.gz    # replaces the binary only
sudo setcap cap_net_raw+ep fogping       # only if you used ICMP option B
sudo systemctl start fogping
```

Schema changes are applied automatically on start.

**From 1.1.0:** the `targets/` directory and its `*.imported` files are no longer
used; delete them.

**From 1.0.x:** `ping.list` and `tcp.list` are no longer read. Either upgrade to
v1.1.0 first and start it once (it imports the lists into the database), then
upgrade to the latest release; or start the new version with a login and add the
targets again in the web UI using **the same names** — history is keyed by name,
so it comes back. The old daily table is dropped (hourly data covers the same span).

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| PING targets at 100% loss, log shows `cannot open an ICMP socket` | ICMP permission missing — see [Allow ICMP](#allow-icmp-ping-without-root). |
| Saving a target says `read-only: configure a login account or restart with --localhost` | No login is configured and fogping is not bound to localhost. Set a login, create the first admin from the machine itself, or use `--localhost` behind a proxy. |
| Saving a target says `admin account required` | You are signed in with a read-only account. Sign in as an admin to change targets. |
| Forgot the only admin password | Stop fogping, run `./fogping reset-password USERNAME` from the install directory, type the new password, start fogping again. |
| Account changes say `accounts are managed on the cluster leader` | This host is a cluster follower. Make the change on the leader; it syncs down. |
| A red bar says `without a login, fogping answers only at localhost, an IP address or a name given with --allow-host` | You opened fogping by a host name and it has no login. Start it with the `--allow-host=` line the bar shows, or set a login. See [reverse proxy](#behind-a-reverse-proxy). |
| Saving a target says `cross-origin request refused` | Your proxy does not forward `Host` — see [reverse proxy](#behind-a-reverse-proxy). |
| `bind: address already in use` | Another fogping is already running (e.g. the service, while you start a second copy by hand). |
| Everyone was logged out | fogping restarted; sessions are kept in memory. |
| `data/` appeared in an unexpected place | fogping was started from another directory; `cd` into the install directory or set `WorkingDirectory=`. |
| After upgrading from 1.0.x there are no targets | List files are no longer read — see [Upgrading](#upgrading). |
| `store init failed: ... permission denied` | The start directory is not writable by the user running fogping — `chown` it. |

## Build from source

Requires Go 1.22+ and a C compiler (SQLite is linked through cgo):

```bash
git clone https://github.com/githubflyideas/fogping.git && cd fogping
CGO_ENABLED=1 go build -trimpath -ldflags "-s -w" -o fogping .
```

Only linux/amd64 is released: cgo rules out cross-compiling the other platforms
from the release runner. A local build links glibc dynamically; the release
tarball is linked statically.

## Design notes


fogping is a minimalist smokeping-like network oscilloscope with SQLite storage:
raw rounds are held hot for 2 days, then rolled up hourly and kept for 93 days
(`--days` to shorten; 93 is the maximum). Burst detection (z-score) writes its verdict alongside each
round, so the ◆ marks on the chart come straight from the store. Built-in Web UI
with native auth — admin and read-only accounts — no Nginx, no Caddy, no
external database. Targets are rows in the same SQLite file; there is no config file.

Sibling project: [pingping](https://github.com/githubflyideas/pingping) — the same
oscilloscope without cgo.

## Zabbix (optional)

fogping can hand its latency summary to Zabbix: median, p90, p99, loss and loss
bursts per target, discovered automatically. It is off unless you start fogping
with `--zabbix` plus a token (`FOGPING_ZABBIX_TOKEN` or
`FOGPING_ZABBIX_TOKEN_FILE`; in Docker `FOGPING_ZABBIX=1`); without `--zabbix`
nothing changes. The template and step-by-step setup are in
[`zabbix/template_fogping/7.0`](../zabbix/template_fogping/7.0/README.md).

For **multi-point monitoring** — the same services watched from several
locations — run one fogping per location and create one Zabbix host per
fogping, each with its own token: Zabbix polls them all and puts the
locations side by side, with per-location triggers. There is no
master/slave mode in fogping and nothing to pair. A complete worked
example (three sites, every step, including how to prove each site is
reporting) is in [docs/ZABBIX.md](ZABBIX.md).
