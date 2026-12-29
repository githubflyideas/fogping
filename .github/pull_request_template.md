<!--
Write the pull request title and body in English only.
The same rule covers code, comments, commit messages and CHANGELOG.md.
Localized UI strings (the language packs in static/i18n.js and
i18n/strings.json) and sample or fixture data are product data and stay
as they are. The English-only guard test enforces this in CI.
-->

## Summary

<!-- What this change does, and why, in one or two sentences. -->

## Changes

<!-- The concrete changes, one bullet each. Name the user-visible
behaviour first, then internals. -->

-

## Tests

<!-- What was run and what passed. Say so explicitly if the full test
suite was not run, and why. -->

- [ ] `go test ./...` passes (includes the English-only guard)
- [ ] New or changed behaviour has a test that fails without this change
- [ ] README and CHANGELOG.md updated if behaviour, version claims or
      numbers changed
