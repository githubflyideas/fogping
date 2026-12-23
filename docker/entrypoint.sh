#!/bin/sh
# Map FOGPING_* env vars to flags, for runners that can set env but not a command
# (Docker Desktop, NAS container managers, RouterOS /container).
# Command-line args are kept and come last, so they win over env on conflict.
set -e

# fogping loads probers from ./probes by default. The image keeps the five
# official ones in /usr/local/share/fogping/probes (outside the /data
# volume); link them in unless /data already has a probes directory of
# its own (yours wins, same rules). A read-only /data just means no
# plugins, which Settings -> Plugins then says.
if [ ! -e ./probes ] && [ ! -L ./probes ]; then
  ln -s /usr/local/share/fogping/probes ./probes 2>/dev/null || true
fi

case "${FOGPING_ZABBIX:-}" in
  1|true|TRUE|yes|on) set -- --zabbix "$@" ;;
esac

if [ -n "${FOGPING_DAYS:-}" ]; then
  set -- "--days=${FOGPING_DAYS}" "$@"
fi

# FOGPING_USER / FOGPING_PASSWD / FOGPING_PASSWD_FILE are read by fogping itself
# from the environment. They are not turned into user=/passwd= arguments here:
# a process's arguments are readable by everyone on the host (ps), its
# environment is not.

exec fogping "$@"
