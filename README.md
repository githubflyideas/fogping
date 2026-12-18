<p align="center"><img src="docs/brand/fogping-logo-light.png" alt="fogping" width="560"></p>

<p align="center">🌐 <strong>English</strong> · <a href="README.zh-CN.md">简体中文</a> · <a href="README.es.md">Español</a> · <a href="README.ar.md">العربية</a> · <a href="README.fr.md">Français</a> · <a href="README.ru.md">Русский</a></p>

<p align="center"><strong>SmokePing-style latency and packet-loss graphs from a single binary.</strong><br>
A 4.5 MB download: run it and open the browser. No Perl, no RRDtool, no web server, no config files.</p>

<p align="center"><a href="https://githubflyideas.github.io/fogping/"><strong>▶ Live demo</strong></a> · <a href="#quick-start">Quick start</a> · <a href="docs/GUIDE.md">Guide</a> · <a href="docs/CLUSTER.md">Clusters</a></p>

<a href="https://githubflyideas.github.io/fogping/"><img src="docs/images/fogping-dashboard.png" alt="The fogping dashboard: per-target latency bands (p10–p90, p25–p75), the median line, a loss strip under each chart, and jitter and loss events marked on the timeline." width="1376"></a>

<sub>The live demo, with simulated data. Every chart is one target: the shaded bands are the spread of round-trip times, the line is the median, and the strip below is packet loss.</sub>

## Why fogping

- **See the whole distribution, not one number.** Every minute fogping sends 20 probes to each target (by default), so a link that is fast on average but spiky shows up as wide bands even when its average looks fine.
- **Loss and jitter are marked for you.** Loss bursts and jitter changes are drawn on the chart and listed under Anomalies.
- **ICMP, TCP and HTTP out of the box;** DNS, LDAP, SMTP, SSH and traceroute as [plugins](plugins/README.md).
- **One file to run, one file of data.** History stays in an embedded SQLite file for up to 93 days. Nothing else to install or back up.
- **Compare sites on one page.** Run fogping in several places as a [cluster](docs/CLUSTER.md) and see the same target from each of them side by side.

| | fogping | SmokePing | Uptime Kuma | gping |
|---|---|---|---|---|
| Latency spread over time ("smoke") | ✅ | ✅ | one line | live only |
| Install | one binary | Perl, RRDtool, web server | Node.js or Docker | one binary |
| Web UI | built in | CGI | built in | terminal |
| History | 93 days, SQLite | RRD files | database | none |
| Several vantage points | built-in cluster | master/slave | — | — |
| Alerts | not yet ([Zabbix endpoint](docs/ZABBIX.md)) | ✅ | ✅ | — |

fogping answers "how good is this link, and since when", not "is it up". If you mainly want an alert when a site goes down, Uptime Kuma is the better fit today.

## Quick start

**Step 1 — download and start it** (Linux x86-64, one command):

```bash
mkdir -p ~/fogping && cd ~/fogping && curl -L https://github.com/githubflyideas/fogping/releases/download/v1.8.12/fogping-v1.8.12-linux-amd64.tar.gz | tar --no-same-owner -xz && ./fogping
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

**Step 4 — add your own targets.** Stop it again and add `--edit` — that
one word is what allows adding, changing and deleting targets in the web
UI:

```bash
./fogping --edit user=admin passwd=change-me
```

Open the UI, click **✎ targets**, add yours. When you are done, stop it
and start again **without** `--edit` (the step 3 line): the UI turns
read-only and safe to share. Forgot the password? Nothing is stored
anywhere — just start again with a new `passwd=`.

Or with Docker (amd64 / arm64 / armv7) — the same steps apply; the words
after the image name are fogping's own, so add a login, or `--edit` and a
login, at the end when you reach those steps:

```bash
docker build -t fogping https://github.com/githubflyideas/fogping.git#main
docker run -d --name fogping --restart unless-stopped -p 8518:8518 -v fogping_data:/data fogping
```

> The first command builds the image from the current source. The image on Docker Hub is no longer updated (it stays at fogping 1.5.1); do not use it.

## Several locations

One fogping measures from where it runs. To watch the same targets from
several places, start one fogping as the **leader** and join the others to it
as **followers**: they pull its target list, probe from where they are, and
report back, so one page compares the sites. A cluster of up to 3 nodes needs
nothing more; larger ones take a [registration key](docs/REGISTRATION.md).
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
| Edit targets | `./fogping --edit user=admin passwd=change-me` |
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
rebinding and HTTP redirects are caught too. It cannot be combined with `--probes`.
