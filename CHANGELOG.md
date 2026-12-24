# Changelog

All notable changes to fogping are documented here. Releases before this
file was added are described on the GitHub Releases page.

## 1.9.22 - 2026-12-25

- **The help text and the footer link point at githubflyideas/fogping.**
  The `--help` guide link and the "fogping on GitHub" footer link still
  pointed at route66traffic66-star/fogping, which no longer exists; both
  now open githubflyideas/fogping.

## 1.9.21 - 2026-12-24

- **Consecutive loss rounds no longer merge into one red wall.** Loss
  bars narrow with the spacing between neighbouring rounds (3px when
  far apart, down to 1px when dense), always leaving a gap, so a long
  full-loss stretch reads as separate rounds.

## 1.9.20 - 2026-12-24

- **Loss bars are drawn per round, thin like vrf-ping.** One bar of at
  most 3px per round at that round's own loss rate, instead of a wide
  block per time bucket at the bucket's pooled rate: a round that lost
  everything now stands at full height. On the hourly tier the bucket
  bars are capped at the same 3px and centred.
- **A revoked node's record can be deleted.** In Settings → Cluster a
  revoked follower gets a Delete button that removes only its record
  row (the same DELETE again); the node does not come back, and a live
  node is never deleted by it.

## 1.9.19 - 2026-12-24

- **The console and the sign-in page speak 17 languages.** Português,
  Deutsch, 한국어, Bahasa Indonesia, Tiếng Việt, हिन्दी, বাংলা, اردو
  (right-to-left), Türkçe and ไทย join English, 中文, Español, العربية,
  Français, Русский and 日本語. The Hindi, Bengali, Urdu, Thai and
  Vietnamese texts have had a review pass; the rest have not yet been
  reviewed by native speakers. The language menu lists all of them.
- **Backpressure waiters wake only once a flush has committed.** Probes
  waiting on a full buffer are no longer woken when a flush merely
  starts, so a failed flush cannot let the buffer grow past its cap
  before its batch goes back. Nothing is dropped, as before; shutdown
  still wakes every waiter and flushes everything.

## 1.9.18 - 2026-12-24

- **A stalled database now applies backpressure instead of dropping
  rounds.** If 10000 rounds are buffered waiting to be written, probing
  waits for the database to catch up; no round is discarded. The wait
  is counted and logged. Shutdown wakes any waiters and flushes
  everything before exiting.

## 1.9.17 - 2026-12-24

- **Probes no longer wait on the database.** Rounds are written by a
  background flusher (every 500 ms, or immediately once 500 rounds are
  queued), so a slow disk or a busy database cannot stall probing.

## 1.9.16 - 2026-12-23

- **Stricter handling of credential headers in HTTP probes.** More
  header spellings are recognised as credentials (masked in API
  answers, exports and the editor), and credential headers are not
  carried across redirects to a different host or from https to http.

## 1.9.15 - 2026-12-23

- **Plugins load from next to the binary.** `probes/` is looked up first
  beside the fogping binary (where the package ships the official five),
  then in the working directory, so starting fogping from anywhere —
  systemd, another directory — still loads them by default. The log and
  Settings → Plugins show the absolute directory in use.
- **The Sites entry says the mode:** Sites (standalone) or
  Sites (cluster), so a follower is recognisable at a glance.
- **The version sits under the logo** in the top bar.

## 1.9.14 - 2026-12-23

- **More time ranges and a search window.** The dashboard ranges now run
  5m, 15m, 30m, 1h, 3h, 6h, 12h, 24h, 3d, 7d, 14d, 30d, 60d and 90d,
  and a search window next to them looks at any past window of at most
  7 days in one query (a longer or backwards window is refused in
  words). Raw samples still keep 2 days and hourly summaries 93; a
  short search window older than the raw tier now reads the hourly
  buckets instead of answering empty.
- **Target names sit on the left, and the name opens the detail card.**
  Hovering the chart no longer pops the card over its neighbours;
  hovering (or clicking) the target's name does. The chart's own
  crosshair tooltip is unchanged.
- **Cluster join info on two lines.** The leader address and the join
  code are shown as two separate, labelled lines to copy one at a time.
- **The read-only role hint is gone from the accounts page.** Unregistered,
  the role picker simply is not there; nothing on the page says why.
- **The UI opens in English** whatever the system language. Picking
  another language in the menu is still remembered.

## 1.9.13 - 2026-12-23

- **Script plugins say which runtime version they need.** Settings →
  Plugins now shows, for DNS, SMTP and SSH, the interpreter with its
  minimum and recommended versions: Python 3.6+ (3.15 recommended),
  Ruby 2.5+ (4.0 recommended), Bash 5.0+ (5.3 recommended, plus GNU
  coreutils). The minimums are what the scripts actually use, declared
  in each manifest's new optional `runtime` field — third-party plugins
  can declare theirs the same way. fogping asks the interpreter
  `--version` at load time: a missing one is "missing runtime", a
  too-old one is "runtime too old" with the found, minimum and
  recommended versions, and the page says to install or upgrade with the
  system package manager and restart. `GET /api/plugins` carries the
  same versions (`runtime_found`/`runtime_min`/`runtime_recommended`
  on a refusal, `runtime` on each official plugin).

## 1.9.12 - 2026-12-23

- **The five probe plugins ship in the package, on by default.** The
  release tarball is one package: the fogping binary, LICENSE, and
  `probes/` with DNS, LDAP, SMTP, SSH and traceroute prebuilt (LDAP and
  traceroute compiled static at the baseline CPU, like fogping itself).
  Unpack and run, and the five types are in the target editor.
  `--no-probes` turns plugins off; `--public-only` turns them off too,
  and an explicit `--probes` with `--public-only` is refused. Plainly:
  by default fogping executes the code in `probes/` with its own
  privileges, and it refuses a `probes/` directory or file that group
  or others can write to, or that another account owns. Third-party
  plugins in the same directory follow exactly the same rules.
- **Missing runtimes are said out loud.** The DNS, SMTP and SSH plugins
  are scripts and need python3, ruby and bash. When one is absent, the
  plugin is refused at load time, Settings → Plugins marks it "missing
  runtime" with the interpreter named (`"runtime"` in
  `GET /api/plugins`), and its type is not offered — instead of every
  round failing to start.
- **Docker image carries the plugins too.** Only the compiled LDAP and
  traceroute plugins work in the image; it has no python3, ruby or
  bash, so the script three show as missing their runtime there.
- The demo shows all five plugins loaded, and the READMEs, guide and
  plugin docs describe the one-package install.

## 1.9.11 - 2026-12-23

- **Plugins are visible in the UI.** Settings gains a Plugins tab: the
  five official probers (DNS, LDAP, SMTP, SSH, traceroute), whether each
  is loaded, installed but not enabled, refused (with the reason) or not
  installed, and the exact install commands. The target editor points
  there while official plugins are missing, and plugin types carry a
  plugin mark in the type list. `GET /api/plugins` reports the same
  state; there is deliberately no one-click install in the page.
- **Plugin manifests can declare more UI.** Optional `icon` (a fixed
  set of names), `labels` per language and `default_port` on the
  manifest, and `labels`, `placeholder` and `unit` on options. The five
  official plugins ship them; older manifests keep working unchanged.
  A plugin target saved without a port takes the manifest's default.
- The demo gains a DNS plugin target and the Plugins tab.

## 1.9.10 - 2026-12-23

- **Sponsor racks removed.** The sponsor rack section is gone from
  all six READMEs, along with SPONSORS.md and its image.

## 1.9.9 - 2026-12-23

- **Offline password reset.** `./fogping reset-password USERNAME`, run
  from the install directory with fogping stopped, sets a web account's
  password directly in `data/users.json` — the way back in when the only
  admin password is lost. In a cluster it runs on the leader; a
  follower's synced account table is refused.
- **The `--edit` flag is removed.** Signed-in admins can always change
  targets and read-only accounts cannot; there is no editing switch.
  `FOGPING_EDIT` is likewise gone from the Docker entrypoint.
- **Hardening.** Stricter validation of untrusted input in cluster
  reporting, and CI/Docker tooling updates.

## 1.9.8 - 2026-12-23

- **Five chart canvas backgrounds.** Settings → Page style gains a
  Chart background row: Obsidian (the original dark canvas, default)
  and Light are free; Slate, Forest and Warm unlock with
  registration, locked in the UI and refused by the API while
  unregistered. The choice persists in the browser, the preview
  updates live, and labels are in all seven languages. On the light
  canvases the colour schemes deepen so the smoke, median line and
  loss marks stay readable.
- **Cluster polish.** A follower's applied revision survives a
  restart instead of briefly reading 0, the account-table log line
  only appears on an actual fresh join, and the follower
  pause/resume refusal now says how to get edit access.

## 1.9.7 - 2026-12-22

- **HTTP targets can carry headers and Basic auth.** Custom request
  headers (one `Name: value` per line) and a Basic-auth user/password
  pair join the HTTP options; setting both Basic auth and an
  Authorization header is refused. Secrets are masked in every API
  answer, export and the editor — sending the mask back keeps the
  stored value, and an imported mask is dropped rather than probed
  with.
- **HTTP phase timing.** Every HTTP round records DNS, TCP, TLS and
  time-to-first-byte (median of the answered probes, or the last
  attempt with its failed stage). The chart tooltip and the detail
  card show the breakdown; `/api/series` rounds carry it as `ph` and
  `/api/summary` as `http_phases`.

## 1.9.6 - 2026-12-22

- **HTTP targets get the right port by default.** The add-target form
  now prefills 443 for https and 80 for http and follows scheme
  changes until you type your own port (before, the port box started
  empty and its spinner started at 1). The server does the same: an
  HTTP target saved without a port takes the scheme's own. Pasting a
  whole URL into the host field splits it into scheme, host, port and
  path, with the URL's port winning. The expected-status field shows
  its label instead of a bare 0.
- **HTTP monitoring grows up.** New options: a keyword the reply body
  must contain, a per-target timeout for slow sites, and POST. Option
  labels are visible and translated in all seven languages. The
  target list shows the full URL. HTTPS rounds record the certificate
  expiry; the dashboard warns when under 30 days remain, and the API
  summary carries `cert_expires`.

## 1.9.5 - 2026-12-22

- **Bigger header, real logo, clearer locks.** The top bar grows and
  the FOGPING wordmark becomes a drawn logo; navigation and tabs get
  larger type. Locked registered features (Dusk theme, chart colour
  schemes) show a lock mark instead of an emoji, and the read-only
  role picker is hidden entirely while unregistered instead of
  offering a disabled option. The chart colour preview is redrawn to
  match the oscilloscope charts. Help and footer links point at the
  project's new home, route66traffic66-star/fogping.

## 1.9.4 - 2026-12-22

- **Cluster reporting keeps paused history.** Rounds collected before a
  target is paused are still reported to the leader instead of being
  discarded, and a round replaced in the same second while a report is
  in flight is no longer marked as reported before it was sent.
- **Anomalies page tells the truth about failures.** Series that fail
  to load are counted and shown instead of silently reading as zero
  anomalies, and the chart cache key includes the target identity so a
  deleted and recreated target never shows the old target's data.
- **Password change race fixed.** Two concurrent changes with the same
  current password no longer both succeed; exactly one wins.

## 1.9.3 - 2026-12-22

- **Chart colour schemes and an Aqua theme.** Settings gains a chart
  colour picker with five schemes: blue/amber (the default) and cyan
  are free; cold white, phosphor and cyan/magenta come with
  registration and can be previewed while unregistered (a preview is
  never stored and reverts on leaving Settings or reloading). The
  legend follows the scheme. A free Aqua page theme joins Light and
  Dark; Dusk stays registered.
- **Read-only accounts come with registration.** Admin accounts stay
  free and unlimited. Unregistered, creating a read-only account or
  demoting one to read-only is refused by the API, and existing
  read-only accounts keep their data but cannot sign in until a key is
  installed again. The account form shows the lock.
- **Registration contact and expiry warning.** The locked hints and
  docs/REGISTRATION.md say where to request a key
  (route66traffic66@gmail.com), and the Registration tab warns 30 days
  before a key expires.

## 1.9.2 - 2026-12-22

- **Oscilloscope charts.** The dashboard chart is redrawn in the
  vrf-ping style: a dark scope screen, true per-packet samples as a
  blue smoke scatter (the raw tier already returned them; the page
  used to aggregate them away), an amber glowing per-round median
  line, loss bars growing inside the plot with burst diamonds and a
  red wall for down stretches, horizontal and vertical grid, and
  dual RTT/loss axes. Panels are 264px tall; the hover detail card
  grows its chart to 420px. The tooltip now shows min/avg/max, mdev,
  p50, the p10-p90 range, and loss with the lost/sent count. On
  hourly ranges (7d/30d) no samples survive rollup, so the scatter
  draws the stored quantile spread instead, and the legend says
  which one is on screen. UI only: no API, collection, or data
  changes.

## 1.9.1 - 2026-12-22

- **Chart tooltip and anomalies page fixed.** 1.9.0 shipped two undefined
  names in the page script: hovering a chart showed no tooltip, and the
  anomalies page never finished loading. The tooltip now anchors to the
  crosshair bucket (SVG elements have no `offsetLeft`, which made its
  position NaN), the anomalies page asks the series API for the selected
  window in minutes (it sent seconds, fetching 60x too much), lists only
  events inside the selected window, and its range select starts from the
  dashboard range with matching options. Browser tests now cover hover
  tooltip placement and the anomalies list.

## 1.9.0 - 2026-12-21

- **Accounts in the web UI.** Settings → Accounts manages admin and
  read-only accounts, stored in `data/users.json` (mode 0600, PBKDF2
  password hashes only). With no login configured yet, the first admin can
  be created from the machine fogping runs on itself — a loopback
  connection, never from the network. Command-line `user=`/`passwd=`
  accounts keep working alongside, always as admins.
- **`--edit` is gone as a switch.** A signed-in admin can always change
  targets; read-only accounts can only look. This changes what an old
  start line means: a deployment that was read-only because it lacked
  `--edit` is now editable by anyone who signs in as an admin, so share
  the page with read-only accounts, not the admin login. With no login
  and no `--localhost` the page stays read-only (and visible to whoever
  can reach the port). The `--edit` flag itself is still accepted and
  ignored, with a note in the log, so old command lines and container
  setups keep starting.
- **Cluster accounts sync from the leader.** The leader's account table
  rides the existing configuration pull to every follower, versioned and
  replaced whole; the same people sign in on every node. On a follower,
  account management is disabled and points at the leader. Leaving a
  cluster keeps the accounts as that host's own; a promoted follower
  leads with the table it has, version continuing; joining (or rejoining)
  a leader overwrites the host's accounts whole, and the web UI warns
  first. Command-line accounts stay per-host and never sync. Password
  hashes travel in the pull and sit in every node's `users.json`, so
  cluster accounts need strong passwords; a leader password change or
  deletion ends that person's follower sessions once it has synced down.
  Details: docs/CLUSTER.md.
- The Anomalies page lists anomaly events (searchable, including
  recovered ones; the first 80 targets when there are more, with a note),
  and charts gained a scrub tooltip. Event markers no longer clutter the
  chart itself.

## 1.8.17 - 2026-12-20

- No user-visible changes. CI now checks gofmt and go vet, gates
  cyclomatic complexity on every file (baseline only ratchets down),
  reports a coverage summary, and runs the ICMP probe tests for real.
  Tests are grouped by feature; the test set is unchanged.

## 1.8.16 - 2026-12-18

- A synced target resumed on a follower runs again at once and stays in the
  follower's reports. Before, a report sent between the resume and the next
  sync told the leader the target was deleted, and the leader removed its
  history from that follower for good. A synced target set aside by a name
  conflict is likewise kept in the reports (inactive), so its history on the
  leader survives the conflict.
- A follower marks rounds as reported only when the leader's answer accounts
  for every round sent (accepted plus dropped); any other answer keeps them
  for the next report.
- A round not yet written to the database is no longer missing from the
  dashboard after its target is removed and loaded again.
- Two rounds of one target in the same second count once in memory, as in the
  database (the later one), so statistics no longer change across a restart.

## 1.8.15 - 2026-12-18

- Behind a reverse proxy without a login, `--allow-host=fogping.example.com`
  (or `FOGPING_ALLOW_HOST`) is all it takes to open fogping by its name; other
  names stay refused against DNS rebinding. When a name is refused, the page now
  shows why and the exact line to add, instead of "Connection lost".
- A join code replayed with a node's name no longer replaces the token of
  that node once it is in service (the replay is refused as a used code or a
  name clash), and gives no token for a revoked node. A lost-reply retry
  still works, now for every node a multi-use code admitted, and used-up
  codes are forgotten when they expire.
- On the leader, a follower's stopped targets are no longer counted in Sites,
  shown on its site dashboard or offered for its charts; their history is
  still kept.
- A follower never stores the temporary rename marker as a target name: when
  a chained rename from the leader collides and the old name was taken
  meanwhile, the target gets a legal stand-in (`name~uidprefix`). A target
  set aside by a rename conflict now also moves out of the way on the next
  configuration, so the leader's names settle without another change.
- When the site being viewed disappears (revoked, or it left), the page
  switches back to this host but stays where you are instead of jumping to
  the dashboard.
- The dashboard no longer queries the database for every target on every
  refresh: a window the in-memory history covers is answered from memory,
  and only a longer one (such as 24 hours at fast probe intervals) reads the
  database.

## 1.8.14 - 2026-12-18

- A target stopped on a follower no longer loses its history on the
  leader: stopped targets stay in the report snapshot marked inactive,
  and only a truly deleted target's history is removed.
- A valid node token is never locked out by bad-token guesses from the
  same address (shared NAT, a revoked node retrying); the address lock
  counts bad tokens only. Reports are also capped per node.
- 24-hour statistics now cover the full 24 hours at fast probe
  intervals instead of only what the in-memory ring holds.
- An HTTP target whose host field contains `host:port` is refused
  instead of silently recording 100% loss.
- Joining again with the same code and node name (the reply carrying
  the token was lost) reissues a token for the same node instead of
  leaving a ghost node eating the node quota.
- Without a login, reads as well as writes refuse a non-local Host
  header (DNS rebinding). Pages are served gzip-compressed.
- ICMP replies arriving after their packet's timeout count as lost.
- The web UI gains a log-out button, a reachable Sites page, stale-data
  clearing when the current site vanishes, and debounced search.
- Sync and report edges: delete-plus-chained-rename, dropped future
  rounds no longer advance `last_t`, hourly reads align the leading
  hour, stopped-synced name conflicts are reported as such, and a
  conflicted rename never stores its temporary park name. Node
  addresses record the real client behind a trusted proxy.

## 1.8.13 - 2026-12-18

- Cluster config and report snapshots work again with the default
  relative `./data` directory: the read-only connection now uses an
  absolute path and is checked at startup.
- Renames in one sync or reload are applied as a batch: swapped,
  chained, delete-and-rename, rename-plus-new-target-taking-the-old-name
  and same-name replacement no longer report false conflicts or cross
  one target's history into another.
- The ICMP socket is close-on-exec, external probers each run in their
  own empty working directory that is removed afterwards, and a prober
  that leaves background children has them stopped with the round.
- Without a login, target and cluster changes are accepted only when the
  page was opened at localhost or an IP address. A web page on another
  domain could otherwise rebind its name to 127.0.0.1 (DNS rebinding) and,
  with a matching Origin, change targets or make a `--localhost --edit`
  instance follow a leader of its choosing. With a login nothing changes.

## 1.8.12 - 2026-12-18

- Retention now archives and prunes each target's complete hours in
  one transaction with an hour-aligned cutoff, so a restart at a
  non-hour time after long downtime no longer drops the partial
  boundary hour without archiving it. A fuller recomputed bucket
  replaces a truncated one left by older releases.
- Hourly rows whose target no longer exists are pruned too.
- Loss-burst detection compares loss rates, not raw lost counts, so
  rounds with different packet counts stay comparable.

## 1.8.11 - 2026-12-18

- Cluster token checks are rate-limited before the token is looked up:
  an address locked out by bad tokens gets `429` even with a valid
  token, on both the config and report endpoints.
- A report from a node that has been revoked is refused inside the
  write transaction, so it can no longer leave data behind; revoking a
  node now removes its data in the same transaction.
- A follower only marks rounds as reported when the leader's answer
  says `ok: true`; a report round with a `null` RTT sample is rejected
  instead of being read as 0 ms.
- Retention archives local rounds that were never rolled up (for
  example after the host was down longer than the raw window) before
  deleting them, instead of losing that history.
- Switching sites clears the previous site's summary at once; the
  cluster page no longer keeps the "left" note after joining again.
- `/api/series/peers` omits `series` for a peer without the target;
  the OpenAPI document and API notes match.
- Shutdown waits for both the background loops and the probe runner.
- The cluster data directory is created `0700`; read-only database
  paths with special characters open correctly.

## 1.8.10 - 2026-12-18

- Fixed a crash when the web UI stopped leading while leader-only
  requests were in flight; a join attempt caught in it could keep its
  address locked out until restart.
- Shutdown waits for the probe, flush, housekeeping and cluster loops
  before closing the database; a sync landing during shutdown no longer
  restarts probes. Cluster requests end with their loop.
- Leaving a cluster: a follower that has left sends nothing more, even
  with a backlog; a failed leave keeps a working follower; leaving no
  longer waits for a pull in flight.
- A round arriving late for a follower hour already kept as a bucket is
  refused (counted as dropped) instead of replacing that hour. The
  roll-up and the deletion of the raw rounds are one transaction.
- A follower keeps its rounds unless the leader's answer is the leader's
  acknowledgement (a proxy's 200 page is not).
- The leader's configuration snapshot no longer waits on the write lock.
- Daily retention runs at the first check from 00:05 on, so a restart
  or a long roll-up no longer skips a day.
- HSTS is added only over direct TLS or from a `--trusted-proxy`.
- An empty chunked body on `POST /api/cluster/leave` and
  `/api/cluster/join-codes` is treated as no body.
- Switching to a site whose summary fails no longer shows the previous
  site's targets.
- `docs/openapi.yaml` describes the answer of `/api/series/peers`.
- Docker: the docs build the image from the current source; the image on
  Docker Hub (1.5.1) is not to be used.

## 1.8.9 - 2026-12-18

- The web UI can also undo a cluster: a follower leaves its leader (keeping
  its synced targets as local ones, or stopping them), and a leader chosen
  in the web UI stops leading. Either way the host is standalone, now and
  after a restart. `POST /api/cluster/leave`.
- Security: with `--public-only`, joining a leader from the web UI could
  reach this machine, the local network or a cloud metadata address. The
  cluster client (join, sync, report) now connects through the same
  public-address check as probes, and no longer uses proxy environment
  variables, so the node token only goes to the leader.
- The 10-second limit on reading a login request now takes effect (it fell
  back to the server's 30-second read timeout).
- A follower's history is kept past the raw window as hourly buckets on
  the leader, like the leader's own; before, its long-range charts were
  empty past the two-day raw window. Schema migrations V8 and V9; the database is backed
  up before upgrading, as usual.
- More accurate statistics: a probe result with a `null` RTT is refused;
  a round with less loss than usual is never marked as a burst; hourly
  loss is weighted by packets and jitter by rounds (older hourly data,
  which lacks the counts, is shown with "≈"); a failed last write on
  shutdown is reported.
- Over HTTPS (or behind a proxy sending `X-Forwarded-Proto: https`),
  responses carry `Strict-Transport-Security`.

## 1.8.8 - 2026-12-18

- Rotated the registration signing keys. Registration keys issued
  before this change are no longer accepted; contact us for a
  replacement if yours stops working after upgrading.
- A cluster can be set up from the web UI: with `--edit`, a standalone host's
  Settings → Cluster makes it the leader (kept across restarts) or joins a
  leader with a join code, without a restart. The join-code panel also shows
  the address and code to paste into the joining host's web UI.
- HTTPS probes with `host_header` send it as SNI and check the certificate
  against it; a redirect is checked against its own host. Raw ICMP replies
  with a malformed IPv4 header length are skipped.
- Shutdown now stops the web server first (in-flight requests finish, five
  seconds at most), then the probes, then flushes and closes the database.
- The web server bounds how long a client may take to send a request or read
  the answer (`ReadTimeout`, `WriteTimeout`, `MaxHeaderBytes`). The sign-in
  request body is read before the address's login slot is taken, so a slow
  client can no longer hold that slot and lock everyone behind the same address
  out of signing in.
- New `--trusted-proxy` (also `FOGPING_TRUSTED_PROXY`): behind a reverse proxy
  the login limit tells clients apart by `X-Forwarded-For`, read from the right
  and only from the proxies you name. The session cookie is `Secure`, and a
  plain-http origin is refused, when the page is served over TLS or the proxy
  says `X-Forwarded-Proto: https`.
- The session table drops expired sessions when a new one is made and holds at
  most 1024.
- The database and its WAL files are created readable by their owner only
  (0600), and a new data directory 0700; `cache_size` and `temp_store` now
  apply to every pooled connection, not only the first. Concurrent flushes of
  buffered rounds are serialized.
- `POST /api/cluster/report` answers 415 for a wrong `Content-Type` and 413
  for a body over 2 MiB. `GET /api/series` and `/api/series/peers` answer 400
  for a `from` or `to` that is not a number or a range that ends before it
  starts. A 500 no longer carries the storage layer's own message; it is in the
  log. API answers carry `Cache-Control: no-store`; every answer has a
  `Permissions-Policy`.
- A follower report that cannot be marked as sent is no longer re-sent in a
  tight loop; maintenance deletes that fail are logged.
- The sign-in page follows the console's theme (`fp_theme`) and language
  (`fp_lang`, seven languages, Arabic right-to-left), is a real form, and
  reports an unreachable server. Charts keep their left-to-right axes when the
  page is right-to-left. The console no longer breaks when the browser refuses
  `localStorage`.
- `targets.schema.json` accepts the type of an external prober; `openapi.yaml`
  gains `node` on `/api/series` and `/api/summary`, and schemas for
  `/api/sites` and `/api/cluster/report`. The release binary is built with the
  same tags as the Docker image. A plugin binary that was committed by mistake
  is removed.

## 1.8.7 - 2026-12-17

- Six full README editions in population order: English, Simplified
  Chinese, Spanish, Arabic, French and Russian, each with the logo
  and a language switcher.
- The web UI now speaks the same six languages (plus Japanese).
  Arabic renders right-to-left; long labels in Spanish, French and
  Russian wrap instead of overflowing controls, navigation and tabs.

## 1.8.6 - 2026-12-17

- While viewing a follower site, the Targets page status badges now
  come from this host's own summary instead of the follower's.
  Switching sites clears pending chart loads from the previous site,
  and the cross-site comparison charts use the reporting node's
  probe interval.

## 1.8.5 - 2026-12-17

- Follower dashboard correctness: the hover detail now requests the
  follower node's series (it previously showed the leader's same-name
  target) and caches per site; series and summary responses that
  arrive after switching sites are no longer cached or drawn under
  the new site; the popup probe interval comes from the follower's
  own summary (`interval_sec`/`pace`) instead of the leader's local
  config. Report batches read the target snapshot and unreported
  rounds in one transaction, and rounds the leader drops are logged
  on the follower instead of passing silently.

## 1.8.4 - 2026-12-17

- Follower dashboard targets now get unique non-zero summary IDs and
  frontend panels are keyed by target UID, so multiple follower cards
  render instead of overwriting one another. The cross-site comparison
  popup stays pinned while expanded, opens by clicking/tapping a chart,
  and closes on an outside click or Escape. When viewing a follower
  site, the Targets page now makes clear that edits apply to this host.

## 1.8.3 - 2026-12-17

- The baseline fix in 1.8.2 was not enough: the release runner had
  moved to Ubuntu 26.04, whose amd64v3 package variants ship a musl
  libc compiled for x86-64-v3, so the static binary still contained
  BMI1 instructions and died with "Illegal instruction" on baseline
  KVM guests. The release workflow now pins ubuntu-24.04 and, before
  publishing, builds with the release flags and runs the binary on an
  emulated baseline CPU (qemu-x86_64 -cpu qemu64); the shipped binary
  is checked the same way.

## 1.8.2 - 2026-12-17

- Release binary is baseline x86-64 end to end: GOAMD64=v1 for the Go
  code and a musl static link with -march=x86-64 for the CGO/SQLite
  side. The previous glibc static link carried AVX/AVX-512 ifunc
  variants (ELF marked x86-64-v3) and died with "Illegal instruction"
  on CPUs/hypervisors without them. The release workflow now fails if
  an above-baseline ISA note sneaks back in.

## 1.8.1 - 2026-12-17

- Sites move into the sidebar: the + next to Sites expands the site
  list, and picking a site shows its dashboard charts on the right
  directly. The dashboard site selector is gone; the sites table
  stays reachable at #/sites.

## 1.8.0 - 2026-12-17

- Follower reporting and Sites: followers push their probe rounds to the
  leader every 20 seconds (batches of 200, backlog drained at once), with a
  complete active-target snapshot that doubles as a heartbeat and propagates
  target deletions. Local targets on a follower report too. Rounds are
  marked reported in the database, so same-second batches and late-flushed
  rounds are not skipped; rounds older than the 6-hour catch-up window are
  counted and logged on both ends, never dropped silently. The leader
  validates reports and drops future/ancient/unknown rounds individually
  with a log line. Join, config and report throttling are separate. The web
  UI gains a Sites page, a dashboard site selector and cross-site chart
  comparison on a shared axis. Schema v7.
- Mobile layout (≤860px): the top bar keeps a flexible search field and
  hides the probe label, and the sidebar becomes a wrapping row of nav
  links above the content.
- Removed the unused vendored `static/echarts.min.js` (charts are plain
  SVG and the file was no longer embedded or served). Added regression
  tests for throttle isolation, chained/swapped renames and flush
  requeue.

## 1.7.1 - 2026-12-17

- Cluster sync hardening: join-code and node-token throttling are separate,
  so join guesses cannot lock out followers polling for config; a failed
  apply or reload now forces a full re-pull instead of trusting the ETag;
  local edits to synced targets reconcile on the next sync; chained or
  swapped target renames in one sync no longer clash; `--leave` recovers a
  damaged `cluster.json`.
- Registration and branding: nil-safe license handling, install/remove hold
  the lock across the file write, logos are fully decoded before they are
  accepted, and logo ETags honour `If-None-Match` lists and weak validators.
- Storage: buffered rounds are requeued (capped) when a flush fails instead
  of being dropped; rollups seek per target; the pre-upgrade backup covers
  pre-1.4 databases and is written atomically; SQLite runs with immediate
  transactions and `synchronous=NORMAL` on every connection.
- `--public-only` also refuses Teredo, discard-only, site-local and other
  special IPv6 ranges; an HTTP target that resolves only to non-public
  addresses is a probe error, not packet loss.
- The unused `/static/` route is gone; only the two pages are embedded.
  Mobile layout keeps the navigation, duration and event grouping rounding
  is fixed, and chart loading follows range changes.
- CI runs the full Go test suite with the race detector; the duplicate
  Docker image workflow is removed and npm updates are tracked.

## 1.7.0 - 2026-12-17

- New web interface, after the FOGPING design system: one column of fog
  charts (p10–p90 and p25–p75 bands, the median line, a loss strip under each
  chart, no-reply stretches hatched), anomalous targets first. Each panel shows
  only the target's name, centred, above its chart. Details open on
  hover in a card that floats over the page: recent p50, p95, jitter, loss,
  30-day availability, the anomalies in the window and the probe settings.
  Pages for anomalies, targets (the editor and import/export, with `--edit`)
  and settings. Light and dark themes; Chinese, Japanese and English. The
  charts are plain SVG: the page no longer loads echarts.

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
- Clusters (docs/CLUSTER.md). `--leader` makes a host the keeper of the
  target list; `--join=URL` with a join code (`FOGPING_JOIN_CODE`) makes another
  follow it. Followers pull the leader's targets every minute (ETag, revision
  number) and probe them from where they are, keeping their own history. A
  follower can stop a synced target locally (`POST /api/targets/{id}/stop`,
  `/resume`) and, with `--edit`, add its own local targets, which sync never
  touches; on a name clash the local target wins and the clash is reported.
  Join codes live in the leader's memory only; node tokens are 256-bit and the
  leader stores only their SHA-256; `cluster.json` is owner-only. Up to 3 nodes,
  the leader included, run without registration: a fourth join is refused, and
  nodes already in never stop. `--leave=keep|stop` leaves. New routes:
  `GET /api/cluster`, `POST /api/cluster/join-codes`,
  `DELETE /api/cluster/nodes/{id}`, `POST /api/cluster/join`,
  `GET /api/cluster/config`. Targets carry an `origin` (`local` or `synced`).
- Cluster pages in the web interface. On a follower the Targets page shows each
  target's source, pauses and resumes synced targets, copies one into a local
  target ("Save as local"), and lists the targets paused here and the leader's
  targets not applied here, with the reason. Settings shows the cluster: on a
  leader its nodes (last seen, configuration up to date or behind, revoke) and
  join codes, shown once with the command to run; on a follower its leader and
  last sync.
- Registration (docs/REGISTRATION.md). A registration key, verified offline
  with the public key fogping carries, raises the cluster node limit to what it
  states and turns on the Dusk theme, a custom logo in place of the FOGPING
  wordmark (PNG, JPEG or GIF, at most 256 KB; no SVG) and a custom header and
  footer line. Without registration the wordmark is fixed.
  Install it in Settings, Registration, or as `fogping.license` in the data
  directory. When a key expires or is removed, nodes already in a cluster keep
  running; only new joins count against the free limit again. New routes:
  `GET/PUT/DELETE /api/registration`, `GET/PUT /api/branding`,
  `GET/PUT/DELETE /api/branding/logo`. `--check`
  reports the key.
- Settings is split into tabs: General, Cluster, Registration and Buy me a
  coffee. The last holds the theme, the logo and the header and footer, shown locked
  until registration; once registered, it is named Style and branding.
  `#/settings/<tab>` opens a tab directly.
- Database schema 6: schema 5 added the cluster tables and revision
  triggers, schema 6 the settings table (logo, header and footer). Upgrading is
  automatic and backs the database up first (`fogping.db.bak-vN`, named after
  the version it held); fogping 1.6 cannot open a database once upgraded.

## 1.6.2 - 2026-12-14

- The web server now bounds slow connections with header and idle
  timeouts.
