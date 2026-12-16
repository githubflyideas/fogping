# Registration

fogping is free. A single host never needs registering, and a cluster of up to
3 nodes (the leader and 2 followers) runs without it.

A registration key gives:

- **more cluster nodes**: as many as the key states, the leader included;
- **the Dusk theme**, next to Light and Dark;
- **a custom logo** in place of the FOGPING wordmark in the top bar: PNG, JPEG
  or GIF, at most 256 KB and 2048 pixels a side (SVG is refused, as it can
  carry script);
- **a custom header and footer**: one line of plain text each, at the top and
  bottom of every page.

Without registration the FOGPING wordmark is fixed.

Settings has four tabs: General, Cluster, Registration and **Buy me a
coffee**. The last one holds the theme, the logo and the header and footer;
before registering, Dusk, the logo and the header and footer are shown there
locked. Once registered, the tab is named **Style and branding** and they
unlock.

## Installing a key

A key is one line of text starting `FPK1.`. Either:

- in the web interface (with `--edit`): **Settings → Registration** tab, paste the
  key, **Register**; or
- put it in `fogping.license` in the data directory and restart.

fogping checks the key's signature offline, with the public key it carries. It
never contacts a server, so registration works on isolated networks. The key
file is written owner-only (0600).

Install the key on the leader: the node limit is checked there, when a node
joins. To have the theme and the header and footer on a follower too, install
the same key there.

`fogping --check` reports the installed key, and the start-up log says whom it
is registered to.

## What happens when a key expires or is removed

- Nodes already in a cluster **never stop** probing. Only new joins are
  counted against the free limit of 3 again.
- The Dusk theme, the logo and the header and footer lock again; the
  wordmark returns and the header and footer leave the pages. The logo and
  the text are kept, and show again with a new key. The Style and branding tab is named Buy me a coffee again.
- A key that has expired is refused when installed.

## API

| Method | Path | |
|---|---|---|
| GET | /api/registration | State: `registered`, `licensee`, `nodes`, `expires`, `node_limit`, and `problem` when the key file cannot be used |
| PUT | /api/registration | Install a key: `{"key": "FPK1.…"}` (`--edit`) |
| DELETE | /api/registration | Remove it (`--edit`) |
| GET | /api/branding | The header and footer, and the logo's tag; empty while not registered |
| PUT | /api/branding | Set the header and footer: `{"header": "…", "footer": "…"}` (`--edit`, registered) |
| GET | /api/branding/logo | The custom logo image; 404 when none or not registered |
| PUT | /api/branding/logo | Set it: the image as the body, PNG, JPEG or GIF, at most 256 KB (`--edit`, registered) |
| DELETE | /api/branding/logo | Remove it (`--edit`) |

Details: [API.md](API.md), [openapi.yaml](openapi.yaml).
