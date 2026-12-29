# fogping

fogping — a lightweight, zero-plugin SmokePing-like tool for Win/macOS/Linux with custom logos & i18n, deployable in 30 seconds.

One file — just download and run. No Perl. No RRDtool. No web server. No config files.

It measures latency and packet loss, and keeps the samples so you can see the shape of a link, not only an average. It does not send alerts.

![fogping](docs/screenshot.png)

## Install

Download the build for your platform from the [Releases](https://github.com/githubflyideas/fogping/releases) page.

- Linux: `pingping-linux-amd64` or `pingping-linux-arm64`
- macOS: `pingping-darwin-arm64`
- Windows: `pingping-<version>-setup.exe`, or a portable `.zip`

There is nothing else to install.

## Run

Linux / macOS:

```sh
chmod +x pingping-linux-amd64
mv pingping-linux-amd64 fogping
./fogping
```

Windows: run the setup, or unzip the portable build and double-click the `.exe`.

Then open <http://localhost:8518>. The first screen asks you to create the admin account. There is no default password.

Stop it with Ctrl-C. On Windows you can also install it as a service:

```bat
pingping.exe install
pingping.exe uninstall
```

`install` asks for Administrator. Your data is kept when you uninstall.

## Add a target

Add targets in the web page. No config file to edit.

- **PING** — ICMP echo to a host, for example `10.0.0.1`
- **TCP** — time to connect to a host and port, for example `www.google.co.jp` port `443`
- **HTTP** — time to the first byte of an HTTP or HTTPS request

Each target has a pace: fast (15 s), normal (60 s, the default), or slow (300 s). You can also set your own interval in seconds.

## Examples

```sh
./fogping --port 9000            # web page on port 9000
./fogping --localhost            # only this machine can open the web page
./fogping --days 90              # keep 90 days of history (default 300)
./fogping --data /var/lib/fogping
./fogping check                  # check the setup, print a report, exit
./fogping version
./fogping help
```

## Import a target list

You can import a list of targets as JSON in the web page. Example:

```json
{
  "format": "netping-targets",
  "version": 1,
  "name": "My targets",
  "targets": [
    {"name": "Gateway", "type": "ping", "host": "10.0.0.1", "pace": "fast"},
    {"name": "Google JP", "type": "tcp", "host": "www.google.co.jp", "port": 443, "pace": "normal"},
    {"name": "Example", "type": "http", "host": "example.com", "port": 443,
     "options": {"scheme": "https", "path": "/"}}
  ]
}
```

Import only adds. A target with a name that already exists is skipped, never changed.

## Data

- If a `data` folder sits next to the program, everything stays in it. The portable Windows build works this way.
- Otherwise data goes to `./data` on Linux/macOS, and to `%ProgramData%\pingping` for an installed Windows service.
- `--data DIR` puts it where you say.

To back up, stop fogping and copy the data folder. To upgrade, stop it, replace the program file, and start it again. Your data and targets stay.

ICMP needs permission on some Linux systems. If PING targets get no replies, run:

```sh
echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/99-fogping.conf
sudo sysctl --system
```

## License

Apache License 2.0. See [LICENSE](LICENSE).
