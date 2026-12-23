<p align="center"><img src="docs/brand/fogping-logo-light.png" alt="fogping" width="560"></p>

<p align="center">🌐 <strong>English</strong> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.es.md">Español</a> · <a href="README.ar.md">العربية</a> · <a href="README.fr.md">Français</a> · <a href="README.ru.md">Русский</a></p>

<p align="center"><strong>SmokePing-style latency and packet-loss graphs from one package.</strong><br>
Unpack it, run it, open the browser. No Perl, no RRDtool, no web server, no config files.</p>

<p align="center"><a href="https://githubflyideas.github.io/fogping/"><strong>▶ Live demo</strong></a> · <a href="#quick-start">Quick start</a> · <a href="docs/GUIDE.md">Guide</a> · <a href="docs/CLUSTER.md">Clusters</a></p>

<a href="https://githubflyideas.github.io/fogping/"><img src="docs/images/fogping-dashboard.png" alt="The fogping dashboard: per-target latency bands (p10–p90, p25–p75), the median line, a loss strip under each chart, and jitter and loss events marked on the timeline." width="1376"></a>

<sub>The live demo, with simulated data. Every chart is one target: the shaded bands are the spread of round-trip times, the line is the median, and the strip below is packet loss.</sub>

## Why fogping

- **See the whole distribution, not one number.** Every minute fogping sends 20 probes to each target (by default), so a link that is fast on average but spiky shows up as wide bands even when its average looks fine.
- **Loss and jitter are marked for you.** Loss bursts and jitter changes are drawn on the chart and listed under Anomalies.
- **ICMP, TCP and HTTP built in;** DNS, LDAP, SMTP, SSH and traceroute as [plugins](plugins/README.md) that ship in the package in `probes/` next to the binary, prebuilt and loaded by default (wherever you start fogping from; a `probes/` in the working directory is the fallback) — Settings → Plugins shows what is loaded, missing its runtime, or refused and why.
- **One package to unpack, one file of data.** History stays in an embedded SQLite file for up to 93 days — ranges from 5 minutes to 90 days, plus a search window for any past week. Nothing else to install or back up.
- **Compare sites on one page.** Run fogping in several places as a [cluster](docs/CLUSTER.md) and see the same target from each of them side by side.

| | fogping | SmokePing | Uptime Kuma | gping |
|---|---|---|---|---|
| Latency spread over time ("smoke") | ✅ | ✅ | one line | live only |
| Install | one package, unpack and run | Perl, RRDtool, web server | Node.js or Docker | one binary |
| Web UI | built in | CGI | built in | terminal |
| History | 93 days, SQLite | RRD files | database | none |
| Several vantage points | built-in cluster | master/slave | — | — |
| Alerts | not yet ([Zabbix endpoint](docs/ZABBIX.md)) | ✅ | ✅ | — |

fogping answers "how good is this link, and since when", not "is it up". If you mainly want an alert when a site goes down, Uptime Kuma is the better fit today.

## Quick start

**Step 1 — download and start it** (Linux x86-64, one command):

```bash
mkdir -p ~/fogping && cd ~/fogping && curl -L https://github.com/githubflyideas/fogping/releases/download/v1.9.18/fogping-v1.9.18-linux-amd64.tar.gz | tar --no-same-owner -xz && ./fogping
```

**Step 2 — open it.** Go to <http://localhost:8518>. A demo target
(`www.google.com`) is already there, so your first graph appears within a
minute. There is no login yet — anyone who can reach the port can look,
which is fine for a first try. The terminal also prints the exact lines
for the next two steps, so you can copy them from there.

**Step 3 — set a login.** Stop fogping (Ctrl-C) and start it with a user
name and a password. Pick your own password — `change-me` is only an
example:

```bash
./fogping user=admin passwd=change-me
```

**Step 4 — add your own targets.** Sign in as the admin, click
**✎ targets**, add yours. A signed-in admin can always change targets —
there is no separate editing switch and no restart to make the page
read-only. Instead, under **Settings → Accounts**, make **read-only
accounts** for everyone who only looks, and admin accounts for the people
who change things. Those accounts are stored in `data/users.json`
(password hashes only). With no login configured yet, the first admin
account can be created from the machine fogping runs on itself
(`http://localhost:8518`, **Settings → Accounts**) — never from the
network. Forgot a `passwd=` password? Nothing is stored — start again
with a new one. A web account's password is reset by another admin under
**Settings → Accounts** — or offline, with fogping stopped:
`./fogping reset-password USERNAME` from the install directory.

Or with Docker (amd64 / arm64 / armv7) — the same steps apply; the words
after the image name are fogping's own, so add a login at the end when you
reach that step:

```bash
docker build -t fogping https://github.com/githubflyideas/fogping.git#main
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping
```

> The first command builds the image from the current source. The image on Docker Hub is no longer updated (it stays at fogping 1.5.1); do not use it.

**Plugins and trust, plainly:** by default fogping executes the code in
`probes/` — the five official plugins in the package, and anything else
you put there, under the same rules. A plugin runs with fogping's own
privileges. fogping refuses a `probes/` directory or file that group or
others can write to, or that another account owns. Start with
`--no-probes` for the built-in types only. The DNS, SMTP and SSH plugins
are scripts and need Python 3.6+ (3.15 recommended), Ruby 2.5+ (4.0 recommended) and Bash 5.0+ (5.3 recommended, with GNU coreutils) on the machine; without one, or with one too
old, Settings → Plugins marks it "missing runtime" / "runtime too old"
with the versions, and its type is not offered. In the Docker image only the compiled LDAP and traceroute
plugins work, for the same reason.

## Several locations

One fogping measures from where it runs. To watch the same targets from
several places, start one fogping as the **leader** and join the others to it
as **followers**: they pull its target list, probe from where they are, and
report back, so one page compares the sites. Accounts are managed on the
leader and sync to the followers, so the same people sign in everywhere;
on a follower they are read-only. A cluster of up to 3 nodes needs
nothing more; larger ones take a [registration key](docs/REGISTRATION.md),
which also unlocks the Dusk theme, extra chart colours, read-only accounts
and custom branding. Admin accounts, the Light/Aqua/Dark themes and the
blue/amber and cyan chart colours are free.
**[How to set one up](docs/CLUSTER.md)**.

Already running Zabbix? Each fogping also has a read-only stats endpoint that
Zabbix can poll instead: **[a worked example with three sites](docs/ZABBIX.md)**.

## Going live

Everything below is a ready-made line — copy it as printed (with your own
password in place of `change-me`):

| I want to… | Run |
|---|---|
| Try it, no login | `./fogping` |
| Require a login | `./fogping user=admin passwd=change-me` |
| Several users | `./fogping user=alice,bob passwd=alice-pw,bob-pw` |
| Edit targets and accounts | sign in as an admin in the web UI |
| Keep 30 days of history (default and max 93) | `./fogping --days=30 user=admin passwd=change-me` |
| Listen on 127.0.0.1 only (behind a proxy) | `./fogping --localhost` |
| Run in the background | `nohup ./fogping user=admin passwd=change-me >> fogping.log 2>&1 &` |
| Check a setup before (re)starting: flags, login, data, port, plugins | `./fogping --check user=admin passwd=change-me` |
| Make a Zabbix token (file mode 600, never printed) | `./fogping --gen-token=zabbix.token` |
| Show all commands | `./fogping --help` |

Arguments can come in any order; the port is always 8518. Every start logs a short
security summary (where it listens, login, editing, Zabbix, plugins); anything exposed
is marked `!`.

**Compare:** the **COMPARE** menu under the chart overlays the previous period, yesterday or last week as a dashed median line.

**Export / import targets:** ✎ targets → ⇩ export / ⇧ import… moves a target list as a JSON file, shared with pingping — see [the guide](docs/GUIDE.md#export-and-import) and the [format spec](docs/targets-format.md).

> **PING shows 100% loss?** Allow unprivileged ICMP once:
> `echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/99-fogping.conf && sudo sysctl --system`
> (TCP targets need nothing.) Other options are in the [guide](docs/GUIDE.md#allow-icmp-ping-without-root).

## More

Everything else lives in the **[full guide](docs/GUIDE.md)**:
[multi-point monitoring with Zabbix](docs/ZABBIX.md) ·
[Docker details](docs/GUIDE.md#docker) ·
[systemd service](docs/GUIDE.md#run-as-a-systemd-service) ·
[reverse proxy](docs/GUIDE.md#behind-a-reverse-proxy) ·
[managing targets](docs/GUIDE.md#managing-targets) ·
[data & backup](docs/GUIDE.md#data-retention-and-backup) ·
[reading the chart](docs/GUIDE.md#reading-the-chart) ·
[upgrading](docs/GUIDE.md#upgrading) ·
[troubleshooting](docs/GUIDE.md#troubleshooting) ·
[HTTP API](docs/API.md) ([OpenAPI 3.1](docs/openapi.yaml)) ·
[build from source](docs/GUIDE.md#build-from-source)

🌐 **English** · [简体中文](README.zh-CN.md) · [Español](README.es.md) · [العربية](README.ar.md) · [Français](README.fr.md) · [Русский](README.ru.md) · [more languages](docs/LANGUAGES.md)

---

Friendly link: [SmokePing](https://github.com/oetiker/SmokePing) ·
Sibling project: [pingping](https://github.com/githubflyideas/pingping) (the same oscilloscope without cgo) ·
[⭐ Star](https://github.com/githubflyideas/fogping) ·
[GitHub Sponsors](https://github.com/sponsors/githubflyideas)

License: Apache 2.0

## Running fogping as a service for other people

`--public-only` (or `FOGPING_PUBLIC_ONLY=1`) makes fogping probe public internet
addresses only. Loopback, private, link-local, carrier-grade NAT, documentation
ranges and the cloud metadata address (169.254.169.254) are refused, checked on the
address actually connected to, so a name that resolves to a private address, DNS
rebinding and HTTP redirects are caught too. Plugins are turned off in this mode; an explicit `--probes` with it is refused.
