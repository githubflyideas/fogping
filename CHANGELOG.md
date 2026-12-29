# Changelog

All notable changes to pingping are documented here. Releases before this
file was added are described on the GitHub Releases page.

## 0.7.19 - 2026-12-25

- New logo: an oscilloscope tile with a cyan double-spike trace. It
  replaces the old mark everywhere — console header, sign-in, settings
  and first-run pages, the favicon, the Windows executable and tray
  icons, and the README banner.

## 0.7.18 - 2026-12-25

- The built-in header logo is larger (30px to 38px), and a custom
  logo is shown taller and wider (52px/380px to 58px/420px).
- The logo preview on the settings page is now a wider box
  (180-320px wide, 64px tall) and fits the image inside it, so a
  wide custom wordmark is no longer shrunk to a sliver.

## 0.7.17 - 2026-12-17

- amd64 release binaries are now built with `GOAMD64=v1` pinned
  explicitly, so they keep running on older x86-64 CPUs instead of
  depending on the Go toolchain default.

## 0.7.16 - 2026-12-16

- Code comments are now English only, enforced by a guard test in CI;
  localized UI strings are unchanged. One error message that was still
  in Chinese now reads in English.

## 0.7.15 - 2026-12-14

- The web server now bounds slow connections with header and idle
  timeouts.
