# Contributing to fogping

Thanks for helping. fogping stays one static binary with no runtime
dependencies, so changes are judged first by what they add to the binary and
to the operator's work.

## Before you start

- **Bugs:** open an issue with the bug template; include the version line fogping prints at start.
- **Features:** open an issue first and describe the problem, so we can agree on the shape before you write code.
- **Security problems:** never in a public issue; see [SECURITY.md](SECURITY.md).

## Building and testing

```bash
go build -o fogping .   # needs a C compiler: SQLite is linked with CGO
go test ./...
```

Browser tests for the web UI live in `browser/` (`npm test` there, with Playwright).
External probers live in `plugins/`; [docs/PROBE-PROTOCOL.md](docs/PROBE-PROTOCOL.md)
describes the protocol they speak.

## Pull requests

- One topic per pull request, with a test where the change can be tested.
- Add a line to [CHANGELOG.md](CHANGELOG.md) for anything a user would notice.
- New UI text goes into every language dictionary in `static/index.html`;
  `i18n_test.go` checks that no key is missing.
- No new Go module dependencies without discussing it in an issue first.

By contributing you agree that your contribution is licensed under the
[Apache License 2.0](LICENSE), like the rest of the project.
