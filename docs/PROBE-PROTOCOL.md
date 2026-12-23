# Probe protocol `fogping-probe/1` — declaring a prober

This is the standard every fogping prober follows, whatever it is written in: Go
compiled into fogping, or Python, Ruby, a shell script or Rust run as a separate
program. Everything here is language-neutral JSON. The Go code in fogping is one
implementation of it, not the definition of it.

This document covers **what a prober declares, how its settings are validated,
how fogping judges what it answers** (sections 1-7), and **how fogping runs a
prober that is its own program** (section 8).

Three files define the standard:

| File | What it is |
|---|---|
| this document | the rules, in words |
| [`probe-manifest.schema.json`](probe-manifest.schema.json) | the manifest's shape, as JSON Schema |
| [`conformance/`](conformance) | test vectors: input and the exact expected result |

If the words and the vectors ever disagree, the vectors are right and the words
are a bug.

## 1. The manifest

A prober declares itself with one JSON object:

```json
{
  "protocol": "fogping-probe/1",
  "type": "dns",
  "label": "DNS",
  "labels": {"zh": "DNS 域名", "ja": "DNS 名前解決"},
  "icon": "globe",
  "uses_port": true,
  "default_port": 53,
  "runtime": {"interpreter": "python3", "min": "3.6", "recommended": "3.15"},
  "options": [
    {"key": "query",   "label": "Name to look up", "labels": {"zh": "要查询的名称"}, "kind": "string", "required": true, "max_len": 253, "placeholder": "example.com"},
    {"key": "record",  "label": "Record type",     "kind": "choice", "choices": ["A", "AAAA", "MX"], "default": "A"},
    {"key": "retries", "label": "Retries",         "kind": "int", "min": 0, "max": 5, "default": 1},
    {"key": "use_tcp", "label": "Use TCP",         "kind": "bool"}
  ]
}
```

| Field | Rule |
|---|---|
| `protocol` | exactly `fogping-probe/1` |
| `type` | lowercase letters, digits, `-`, `_`; starts with a letter; at most 32 characters. The value targets carry in their `type` field. |
| `label` | 1-16 characters; what the UI shows |
| `labels` | optional: `label` in other languages, keyed by language code (`zh`, `ja`, `pt-BR`); at most 16 languages, each value 1-16 characters on one line. The UI falls back to `label` |
| `icon` | optional: the picture the UI shows for this type, one of `globe`, `directory`, `mail`, `terminal`, `route`, `plug`, `activity` |
| `uses_port` | the target has a meaningful `port` (default false) |
| `default_port` | optional: the port a target gets when the user leaves it 0. `0` (the default) means no default; otherwise 1-65535, and only with `uses_port` |
| `runtime` | optional, script probers: `{"interpreter", "min", "recommended", "note"}` — the interpreter the `#!` line runs (plain program name, must match), the oldest version that works, the recommended version, and other tools the script calls. fogping asks the interpreter `--version` at load time; missing or too old refuses the plugin with the versions named |
| `options` | at most 20 option specs (default none) |

Fields not listed here are ignored, so version 1 can gain optional fields
without breaking older readers.

### Option specs

| Field | Rule |
|---|---|
| `key` | lowercase letters, digits, `_`; starts with a letter; at most 32 characters; unique within the prober |
| `label` | non-empty; what the form shows |
| `labels` | optional: `label` in other languages, keyed by language code; at most 16 languages, each value 1-64 characters on one line |
| `help` | optional tooltip text |
| `placeholder` | optional: the hint shown inside an empty input, at most 128 characters on one line |
| `unit` | optional: the short suffix shown after the input (`ms`, `hops`), at most 16 characters on one line |
| `kind` | `string`, `int`, `bool` or `choice` |
| `required` | the target cannot be saved without a value (unless there is a `default`) |
| `default` | used when the value is missing; must itself pass the spec |
| `min`, `max` | `int`: inclusive range. `min` defaults to 0. `max` 0 or absent = no upper bound |
| `max_len` | `string`: at most this many characters (default 256) |
| `choices` | `choice`: the allowed values, at least one |

## 2. Validating settings

A user's settings for a target arrive as one flat JSON object. Every
implementation turns it into the canonical object, or an error, by these rules,
in this order:

1. A key the spec does not declare is an error `unknown_option`.
2. For each declared option, in declaration order:
   - A string is trimmed. A value that is absent, `null` or an empty string is
     **missing**.
   - A missing value takes the `default` if there is one; otherwise it is an
     error `required` if the option is required; otherwise it is left out.
   - A present value is checked by `kind`:
     - `string`: must be text (`wrong_type`), no control characters
       (`bad_value`), at most `max_len` characters (`too_long`).
     - `choice`: must be text (`wrong_type`) equal to one of `choices`,
       case-sensitively (`bad_choice`).
     - `int`: must be a JSON number with no fractional part (`wrong_type`; text
       such as `"2"` is not accepted) within `min`..`max` (`out_of_range`).
     - `bool`: must be `true` or `false` (`wrong_type`). `false` and `0` are
       values, not missing.
3. The canonical object holds only the options that have a value. Its encoded
   size is at most 4096 bytes (`too_large`).

The first error found is the one reported.

## 3. Error codes

Programs branch on the code; people read the message. Wording is not part of the
standard, codes are.

| Code | Meaning |
|---|---|
| `bad_protocol` | not a manifest object, or `protocol` is not `fogping-probe/1` |
| `bad_type` | `type` breaks its rule |
| `bad_label` | a `label` is empty or too long, or a `labels` map breaks its rule |
| `bad_icon` | `icon` is not one of the seven names |
| `bad_default_port` | `default_port` is outside 0-65535, or set without `uses_port` |
| `bad_runtime` | `runtime` breaks its rule, or names a different interpreter than the `#!` line |
| `bad_key` | an option `key` breaks its rule |
| `duplicate_key` | two options share a key |
| `bad_kind` | `kind` is not one of the four |
| `missing_choices` | a `choice` option has no `choices` |
| `bad_default` | a `default` fails its own spec |
| `too_many_options` | more than 20 options |
| `unknown_option` | settings contain a key the spec does not declare |
| `required` | a required option has no value |
| `wrong_type` | the value is the wrong JSON type |
| `out_of_range` | an `int` outside `min`..`max` |
| `bad_choice` | not one of `choices` |
| `too_long` | a string longer than `max_len` |
| `bad_value` | a string with control characters; also a `placeholder` or `unit` that is empty-but-present, multi-line or too long |
| `too_large` | manifest over 64 KB, or settings over 4096 bytes |

## 4. Staying compatible

- Within `fogping-probe/1` the standard only grows: new optional manifest fields,
  new optional option fields, new error codes for new checks. A change that makes
  an accepted manifest or settings object invalid needs `fogping-probe/2`.
- Once a prober has shipped, its options are not renamed or retyped, and a new
  option is optional or has a default. Stored targets and exported target files
  keep working across versions.
- Settings are stored and exported as written, in plain text. A prober that needs
  a password has to wait for the secrets mechanism; do not put one in an option.

## 5. Proving your implementation

An implementation in any language is conformant when it gives the expected
answer for every vector:

- [`conformance/manifest.json`](conformance/manifest.json): each entry is a
  manifest and either no `error` (must be accepted) or the code to report.
- [`conformance/options.json`](conformance/options.json): each entry is a set of
  option specs, a user's `input`, and either the exact canonical `want` or the
  `error` code. Compare as JSON, so `2` and `2.0` are the same number.

A library for another language should check itself against these files. To add a rule, add vectors first.

## 6. In Go

Inside fogping a prober registers with `registerProber` and its `options` are the
same specs, Go struct tags matching the JSON above. [OPTIONS.md](OPTIONS.md) is
the short guide for that route.

## 7. What a prober answers for one round

A prober's answer is **untrusted input**, because the prober may be someone
else's program. fogping accepts it only if all of this holds, and otherwise
discards the round and records a probe failure.

One JSON object, at most 64 KB, nothing after it. Either a measurement:

```json
{"protocol": "fogping-probe/1", "sent": 10, "received": 9, "ms": [12.1, 12.4, 11.9, 12.0, 13.2, 12.2, 12.5, 12.3, 12.8]}
```

or the prober's own failure to measure at all:

```json
{"protocol": "fogping-probe/1", "error": "dns: no such host"}
```

| Rule | Code |
|---|---|
| `protocol` is exactly `fogping-probe/1` | `bad_protocol` |
| a JSON object, within 64 KB, one value only, `sent`/`received`/`ms` present together and of the right JSON types (counts are whole numbers, `ms` a list of numbers) | `bad_result` |
| exactly one of {`sent`, `received`, `ms`} or `error`: not both, not neither | `ambiguous` |
| `error` has text after trimming | `bad_error` |
| `1 <= sent <= packets` (the number fogping asked for) and `0 <= received <= sent` | `bad_counts` |
| `ms` has exactly `received` entries, each a finite number from 0 to 600000 | `bad_samples` |

An `error` answer is valid: it is stored as a round that could not be measured
(the same as a built-in probe failure: not loss, left out of every statistic).
Its text is cleaned to one line and cut at 200 characters. Unknown fields are
ignored. The vectors are [`conformance/round.json`](conformance/round.json).

A prober that returns fewer probes than asked (`sent` < `packets`) is allowed;
more is not. Lost probes are not listed in `ms`.

## 8. Running a prober that is its own program

fogping loads external probers from `probes/` next to the binary by
default (a `probes/` in the working directory is the fallback; the log
and `GET /api/plugins` report the absolute directory in use): the release
package ships the five official probers there, prebuilt. `--no-probes`
turns loading off, and `--public-only` turns it off too (an explicit
`--probes` with `--public-only` is refused). Either way,
`GET /api/plugins` (session) reports the state — on or off, what loaded,
what was refused and why, and which plugin directories are installed — so
the UI can show an installed-but-off prober instead of nothing. A plugin
copied in after start shows as installed and loads at the next start. The
official five and third-party probers follow exactly the same rules;
there is no special channel.

**Layout.** Each prober is a directory under `probes/` — next to the
fogping binary first, else in the working directory:

```
probes/
  dns/
    manifest.json     the manifest of section 1; "type" must equal the directory name
    probe             an executable file: a script with a #! line, or a binary
```

A directory that breaks any rule is skipped with a log line and never stops
fogping: no `manifest.json`, an invalid manifest, a directory name different
from `type`, a `type` already taken (a built-in cannot be replaced), `probe`
missing, not a regular file, without the execute bit, or writable by group or
others. A script prober whose interpreter (its `#!` line) is not installed on
the machine is refused the same way at load time, with the interpreter named
(`"runtime"` in the `GET /api/plugins` refusal): its type is not offered,
instead of every round failing to start. The official DNS, SMTP and SSH
probers are scripts and need Python 3.6+ (3.15 recommended), Ruby 2.5+ (4.0 recommended) and Bash 5.0+ (5.3 recommended, with GNU coreutils);
when the interpreter is present but older than the manifest minimum, the
plugin is refused the same way, marked "runtime too old" with the found,
minimum and recommended versions in the refusal
(`runtime_found`/`runtime_min`/`runtime_recommended`). Install or upgrade
with the system package manager (for example `apt install python3 ruby bash`,
`dnf install python3 ruby bash`, `apk add python3 ruby bash`) and restart
fogping. LDAP and traceroute are compiled and need nothing.

**Trust.** A prober is a program that runs with the same privileges as fogping, on
every round. fogping limits what it can cost (the deadline, the output cap, at most
8 at once, an empty environment, the resource limits below) but it does not
sandbox it: a prober can read the files and reach the network that the fogping
account can. Install only probers you
trust, and run fogping as an ordinary account, never as root. To keep a stranger
from planting one, fogping refuses a `probes/` directory, a prober directory or a
`probe` file that group or others can write to, or that another account owns.

**One process per round.**

- Request: one JSON object on standard input,
  `{"protocol", "type", "host", "port", "packets", "gap_ms", "timeout_ms", "options"}`.
  `options` is the canonical object of section 2, `{}` when there is none.
  **Nothing is passed on the command line, and the environment holds only
  `PATH=/usr/local/bin:/usr/bin:/bin`**, so a value can never become part of a
  shell command line or be read from `ps`, and fogping's own settings never reach
  a prober.
- Answer: one JSON object on standard output (section 7). Standard error is
  logged, cut at 2 KB, and never interpreted. A zero exit status is not required
  or trusted: only a valid answer counts, and a non-zero exit is a failed round.
- Deadline: `packets * (gap_ms + timeout_ms)` plus 5 seconds. Then the prober and
  everything it started are killed (SIGKILL to its process group). A target that is
  stopped or deleted kills its running round at once.
- Working directory: one empty directory, shared by all probers, removed when
  fogping exits.
- Concurrency: at most 8 prober processes run at once, across all targets.
- Resource limits, set on the prober's own process (and inherited by anything it
  starts): CPU time no more than the deadline, 1 GiB of address space, files no
  larger than 16 MiB, 256 open files and sockets, no core dumps, and no new
  privileges (`PR_SET_NO_NEW_PRIVS`: running a setuid program gains nothing). A prober that hits
  one is stopped, and the round is one that could not be measured.
- A failed round (killed, crashed, bad answer) is recorded as a round that could
  not be measured: not loss, left out of every statistic.

A prober's output is judged by section 7 whatever its exit status was.
