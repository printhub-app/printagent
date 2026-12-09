<img src="docs/logo.svg" alt="PrintHub" width="72">

# printagent

A small, read-only SNMP agent that finds network printers, reads their counters, supply levels and
status, and sends them to a print fleet monitoring platform.

## Download

Static binaries for Windows, macOS and Linux (including the Raspberry Pi), with their SHA-256 in
`SHA256SUMS`, are on the [releases page](https://github.com/printhub-app/printagent/releases/latest).
On Windows, a double click on the exe starts a guided install; on Linux, the Raspberry Pi and macOS,
`sudo printagent setup` does the same (see [Guided install](#guided-install)). Step by step, in
French: [Windows](docs/installation-windows.md), [Linux, Raspberry Pi and macOS](docs/installation-linux-macos.md).

## What it can and cannot do

- It only sends SNMP GET, GETNEXT and GETBULK requests. There is no write (SET) operation in the code.
- It can only query three standard subtrees and five single vendor objects, enforced before any
  packet is sent ([allowlist.go](internal/snmp/allowlist.go)):
  - `1.3.6.1.2.1.1` system (description, name, location, uptime)
  - `1.3.6.1.2.1.25.3` HOST-RESOURCES-MIB devices (printer model, status, error flags)
  - `1.3.6.1.2.1.43` Printer-MIB (serial number, counters, supplies, colorants)
  - `1.3.6.1.4.1.2435.2.3.9.4.2.1.5.5.8.0` Brother maintenance records (toner and drum life left),
    asked only of Brother printers
  - `1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.6.0` and `.7.0` HP black and colour page counts, asked only of
    HP printers
  - `1.3.6.1.4.1.1248.1.2.2.27.1.1.3.1.1` and `.4.1.1` Epson black and colour page counts, asked only
    of Epson printers
- It never reads `sysContact`, print jobs, user names or anything outside printers.
- Its only other traffic is the upload of readings to the platform, when a server is given: an
  HTTPS POST carrying the token of the agent, directly or through a proxy (see below). Host names
  given as targets are resolved through the DNS of the machine.
- One static binary per platform, no runtime to install. Three external dependencies:
  [gosnmp](https://github.com/gosnmp/gosnmp), and [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys)
  and [golang.org/x/term](https://pkg.go.dev/golang.org/x/term), maintained by the Go team, for the
  Windows service and the hidden input of the token in the guided install.

## Usage

```
printagent discover                                # scan the machine's own network(s)
printagent discover 192.168.1.0/24                 # find SNMP devices, flag printers
printagent read 192.168.1.50                       # read one printer, JSON on stdout
printagent read copier-lobby.example.local         # a printer known by its host name
printagent scan -o reading.json 192.168.1.0/24     # discover, then read every printer
printagent read -replay walk.snmpwalk 192.168.1.50 # read from a recorded walk instead of a printer
printagent scan -server https://printhub.example.com 192.168.1.0/24   # read, then send
printagent run -server https://printhub.example.com 192.168.1.0/24    # read and send every 15 min
printagent run -archive-days 7 192.168.1.0/24                          # read every 15 min, keep the files
printagent setup                                                       # guided install (see below)
printagent service install                                             # run as a service (see below)
```

Options: `-community`, `-snmp-version 1|2c|3`, `-port`, `-timeout`, `-retries`, and for discovery
`-concurrency` (16), `-rate` (50 addresses per second), `-max-hosts` (1024) and `-probe-timeout`
(1 second). SNMPv3: `-v3-user`,
`-v3-level`, `-v3-auth`, `-v3-priv`, with passwords taken from `PRINTAGENT_V3_AUTH_PASS` and
`PRINTAGENT_V3_PRIV_PASS` so they never appear in the shell history.

Targets are IPv4 addresses, CIDR ranges and host names. A host name is resolved to its IPv4
address each time it is queried, so a printer whose address changes (DHCP) is still found; it is
never expanded as a range. Without targets, the agent queries the local networks of the machine (a
network larger than `-max-hosts` is narrowed to the /24 of the machine). `run` and `service install`
take `-exclude` for addresses and ranges to leave out.

Discovery probes the addresses that stayed silent a second time, at least 10 seconds after it
started: a printer in sleep mode can answer its first request too late, and that request wakes it
up. On a network with many empty addresses, discovery takes about twice as long (2 minutes for a
/22).

Requests wait 3 seconds by default. When a printer does not answer GETBULK in time (some Brother
models never do, some HP answer too slowly for large tables), the agent goes on with GETNEXT, one
object at a time, from where it stopped.

Replay files are Net-SNMP walks recorded with `snmpwalk -ObentU <printer> 1.3.6.1`. A replayed
reading is dated with the modification time of the file. Its address is the one given after the
file, or else the name of the folder when that is an IP address (a walk saved as
`192.168.1.50/walk.snmpwalk`). Without either, the reading is addressed `replay:<file>` and cannot be sent to the platform,
where it would replace the address of the printer.

A reading with no model, serial number or counter (the printer stopped answering, or the walk was
cut short) carries a warning saying it is incomplete.

## Running unattended

`run` and the service run the same loop:

- **Discovery** at start, then every discover interval (4 hours for the service; for `run`, the
  value of `-interval` unless `-discover-interval` is given). When it finds nothing, as when the
  network is not up yet after a boot, it comes back at the next reading rather than hours later.
  A printer found once stays in the readings while it has answered a discovery or a reading in the
  last 7 days: one asleep during a discovery is still read every hour (unreachable until it wakes
  up) instead of vanishing until the next discovery, and one removed for good leaves after a week.
- **Readings** of the printers found, at start, then every read interval (1 hour for the service,
  `-interval` for `run`). A reading costs a few dozen SNMP packets per printer. Host names are
  resolved again at each reading; a name that does not resolve is logged and skipped for the round.
- **Known printers**: the printers found are kept in `printers.json` in the data directory. After
  a restart (an update, a change of settings, a reboot), the agent reads them at once and searches
  again when the discovery was due, instead of querying the whole range first. The list is used
  only when the targets, exclusions and SNMP settings are those it was found with, and for a week
  at most.
- **Archive**: each round is written as `readings/YYYYMMDD-HHMMSS.json` (local time) in the data
  directory, in the same JSON as `scan -o`, and removed after the archive days (30 for the
  service; none for `run` unless `-archive-days` is given). It works without a platform: the
  readings can then be collected from the folder.
- **Queue**: with a platform, each round goes to `queue/` in the data directory, then the queue is
  sent, oldest first. What the platform did not take stays on disk, in order, for the next round,
  across restarts. Past 50,000 readings or 200 MB, the oldest files are dropped, with a line in the
  log. A file that cannot be read is renamed `.illisible`, and one the platform refuses for good
  (HTTP 400, 413 or 422, which would come back the same) is renamed `.refuse`: both stay on disk to
  be looked at, and the files after them still go.
- A refused token stops the agent: waiting will not fix it. As a service, it then exits with code
  3, which neither Windows nor systemd restarts; under launchd, which would, it exits 0 instead,
  after writing the reason in the log. An invalid config file does the same.

## Guided install

`printagent setup` asks a few questions in the console, then installs the service: the address of
the platform (`https://` is added when left out, the address of the examples is refused), the token
(hidden while typed or pasted), the ranges to read (Enter alone: the local networks of the machine,
which it lists) and the SNMP community. It tries the platform with the token before going on: a
refused token is asked again, and an unreachable platform offers to try again, change the address
or the token, go through a proxy, or go on anyway, with the likely cause of the failure (name,
firewall, proxy or certificate). A summary comes last, before anything is written. Once the service
is installed, it follows the first round in the log, with a progress bar of the discovery and the
readings (addresses probed, printers found so far), and ends on
"everything works" or on what to fix, within four minutes; after an update or a change, it ends as
soon as the restarted agent has sent its readings. Enter stops the wait at any time; the agent goes
on in the background.

On Windows, a double click on `printagent.exe` starts it: without arguments, in a console window of
its own, the program runs `setup` instead of printing its help. It asks for administrator rights
through the UAC prompt, goes on in the elevated window, and waits for Enter before that window
closes. From a terminal, `printagent` without arguments still prints its help. On macOS and Linux:
`sudo printagent setup`.

When the service is already installed, `setup` shows its state, its version and its settings, and
offers to change the address of the platform, the token, the ranges or the community (the service
restarts to take them), to update the service with the running program, or to uninstall it.
SNMPv3, the intervals and the other settings stay with `service install` and `service configure`.

## Running as a service

`printagent service install` takes the options of `run` with service defaults (`-read-interval 1h`,
`-discover-interval 4h`, `-archive-days 30`), checks them, writes the config file, stores the token
and the passwords in separate private files, copies the program to its system folder, registers the
service and starts it. Then:

```
printagent service status      # state, settings, archived rounds, queue, last line of the log
printagent service stop
printagent service start
printagent service configure   # change some settings, then restart (see below)
printagent service update      # run with the new program: replaces the installed one, keeps the rest
printagent service uninstall   # stops and removes the service; its files stay
printagent service run         # what the service starts; also runs in a terminal to try a config
```

The token comes from `PRINTAGENT_TOKEN` or `-token-file`, the SNMPv3 passwords from
`PRINTAGENT_V3_AUTH_PASS` and `PRINTAGENT_V3_PRIV_PASS`, the proxy password from
`PRINTAGENT_PROXY_PASS`: never from the command line. Without `-server`, readings are only archived.

### Changing the settings

`service configure` takes the options of `install` and changes only those given; the others keep
their value. Targets given replace those of the config, `-local` goes back to the local networks of
the machine, `-exclude ""` clears the exclusions. A token in `PRINTAGENT_TOKEN` or `-token-file`
replaces the stored one, and so do the passwords when their variables are set. When the platform,
the token or the proxy change, the platform is tried first and nothing is written if it fails
(`-no-check` writes anyway). Then the config is saved and the service restarted.

```
PRINTAGENT_TOKEN=... printagent service configure -server https://printhub.example.com
printagent service configure 192.168.10.0/24 192.168.11.0/24
printagent service configure -local -community internal
```

Editing the config file, then `service stop` and `service start`, also works.

### Updating

Download the new binary, then run `setup` with it and choose to update (a double click on Windows,
`sudo ./printagent-… setup` elsewhere), or run `service update` with it, in an administrator
PowerShell on Windows or with `sudo` elsewhere:

```
.\printagent-windows-amd64.exe service update       # Windows
sudo ./printagent-linux-amd64 service update          # Linux (or -linux-arm64, -linux-arm)
sudo ./printagent-darwin-arm64 service update         # macOS
```

It checks that the new version accepts the config file, stops the service, copies itself over the
installed program, brings the service to the settings of the new version (account and folder rights
on Windows, the unit on Linux, the job on macOS) and starts it again. The config, the token, the
archive and the queue stay; readings that wait are sent at the next round. When the service was
installed with `-config` or `-data`, give the same options to `update`. Then check:

```
printagent version             # the installed program, from its folder
printagent service status      # the last line of the log names the version that started
```

By hand, the same comes down to `service stop`, replacing the program in its folder
(`%ProgramFiles%\printagent\printagent.exe` or `/usr/local/bin/printagent`) and `service start`;
only `update` also brings the service to the settings of the new version.

**Windows** (administrator PowerShell, `printagent-windows-amd64.exe`): the program is copied to
`%ProgramFiles%\printagent\printagent.exe`, and its files go to `%ProgramData%\printagent`, a folder
restricted to SYSTEM, the administrators and the service itself since it holds the token. The
service `printagent` runs as LocalService, with the rights of a plain user, under its own SID
(`NT SERVICE\printagent`), which alone is given the folder; an install by printagent 0.3.2 or
earlier ran as LocalSystem, and `service update` moves it. It starts automatically (delayed, after the other services), and Windows restarts it 1
minute after a crash, 1 minute after a second one, then 5 minutes after each later one, counting
again after a day without crash. `sc query printagent` and `services.msc` show it too.

**Linux** (`sudo`, systemd): the program is copied to `/usr/local/bin/printagent`, the config and
secrets go to `/etc/printagent` (mode 0700), the log, archive and queue to `/var/lib/printagent`.
The unit `/etc/systemd/system/printagent.service` is enabled and started:

```
[Service]
ExecStart=/usr/local/bin/printagent service run -config /etc/printagent/config.json -data /var/lib/printagent
Restart=always
RestartSec=60
RestartPreventExitStatus=3
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
ReadWritePaths=/var/lib/printagent
```

(an extract: the unit also protects the kernel, the clock and the cgroups.) It runs as root, which
owns its config, but without any capability. It starts after `network-online.target`. Its output also goes to `journalctl -u printagent`.

**Raspberry Pi**: Raspberry Pi OS is Debian with systemd, so the Linux service applies. Take
`printagent-linux-arm64` on a 64-bit Raspberry Pi OS and `printagent-linux-arm` on a 32-bit one, on
every model: the arm binary is built for ARMv6, so it runs on the first Raspberry Pi and the Pi Zero
as well as on the later ones. `dpkg --print-architecture` tells which: `arm64` or `armhf`.

**macOS** (`sudo`, launchd, `printagent-darwin-arm64` or `printagent-darwin-amd64`): the program is
copied to `/usr/local/bin/printagent`, and the config, secrets, log, archive and queue go to
`/Library/Application Support/printagent`, for root only (mode 0700). The job
`/Library/LaunchDaemons/printagent.plist`, labelled `printagent`, is loaded in the system domain
(`launchctl bootstrap system`), where it runs as root:

```xml
<key>ProgramArguments</key>
<array>
	<string>/usr/local/bin/printagent</string>
	<string>service</string>
	<string>run</string>
	<string>-config</string>
	<string>/Library/Application Support/printagent/config.json</string>
	<string>-data</string>
	<string>/Library/Application Support/printagent</string>
</array>
<key>RunAtLoad</key>
<true/>
<key>KeepAlive</key>
<dict>
	<key>SuccessfulExit</key>
	<false/>
</dict>
<key>ThrottleInterval</key>
<integer>60</integer>
<key>ExitTimeOut</key>
<integer>20</integer>
```

It starts at boot, and launchd starts it again when it ends with an error or on a signal, as after a
crash or a `kill -9`: at once if it had run for a minute, otherwise a minute after its last start.
launchd has no equivalent of `RestartPreventExitStatus`, hence the exit status 0 after a fatal
error, which launchd leaves alone; the agent then stays stopped until `service start` or the next
boot, as it does after a `kill -TERM` that does not come from `service stop`. `service stop`
unloads the job (`launchctl bootout`), since launchd would start a killed agent again; the job stays
in `/Library/LaunchDaemons` and starts again at the next boot, as a stopped service on Windows or
Linux. `launchctl print system/printagent` shows it too. macOS may list it in System Settings,
General, Login Items & Extensions, where it has to stay allowed to run in the background. With
FileVault, it starts only once the disk is unlocked at boot.

### Files

| File | Content |
| --- | --- |
| `config.json` | Settings, below |
| `token`, `v3-auth-pass`, `v3-priv-pass`, `proxy-pass` | Secrets, next to `config.json`, readable by the service only |
| `printagent.log` (and `.1` to `.3`) | Log, rotated at 5 MB |
| `readings/YYYYMMDD-HHMMSS.json` | One file per round, same JSON as `scan -o` |
| `queue/` | Readings the platform has not received yet |
| `printers.json` | Printers found, read at once after a restart |
| `progress.json` | Where the current discovery or reading stands, shown by the wizard |

### Config file

```json
{
  "targets": ["192.168.1.0/24", "copier-lobby.example.local"],
  "exclude": ["192.168.1.1"],
  "snmp": { "version": "2c", "community": "public", "port": 161, "timeout": "3s", "retries": 1 },
  "discovery": { "concurrency": 16, "rate": 50, "maxHosts": 1024, "probeTimeout": "1s" },
  "server": "https://printhub.example.com",
  "proxy": "http://agent@proxy.example.com:3128",
  "readInterval": "1h",
  "discoverInterval": "4h",
  "archiveDays": 30
}
```

| Setting | Default | Meaning |
| --- | --- | --- |
| `targets` | `[]` | Addresses, ranges and host names; empty for the local networks |
| `exclude` | `[]` | Addresses and ranges left out |
| `snmp` | as above | Also `v3User`, `v3Level`, `v3Auth`, `v3Priv` with `"version": "3"` |
| `discovery` | as above | Same as the discovery options |
| `server` | none | The platform; without it, readings are only archived |
| `proxy` | none | Proxy for the upload, see below |
| `allowHTTP` | `false` | Accept a platform in plain HTTP, on a test network |
| `readInterval` | `"1h"` | Between two readings, 1 minute to 168 hours |
| `discoverInterval` | `"4h"` | Between two discoveries, at least `readInterval` |
| `archiveDays` | `30` | Days each round is kept; 0 for none, with a `server` only |

A setting left out keeps its default; an unknown setting is refused, as a likely typo.

### Proxy

`-proxy` (or `PRINTAGENT_PROXY`, or `proxy` in the config file) takes an `http`, `https` or
`socks5` address, with an optional user. Its password comes from `PRINTAGENT_PROXY_PASS` (stored as
`proxy-pass` by `service install`) and is refused inside the address. Without the setting, the proxy
of the environment (`HTTPS_PROXY`, `NO_PROXY`) still applies. Only the upload goes through the
proxy: SNMP stays on the local network. Proxies that require Windows authentication (NTLM,
Kerberos) are not supported yet.

## Sending readings to the platform

With `-server` (or `PRINTAGENT_SERVER`), `read` and `scan` post their readings to
`<server>/api/agent/v1/readings` instead of printing them (`-o` still writes the file), and `run`
does it in a loop every `-interval` (15 minutes by default), until stopped.

- The token of the agent, shown once when the agent is created in the platform, is read from
  `PRINTAGENT_TOKEN` or from the file given by `-token-file`, never from the command line, where
  the shell history and the process list would show it.
- HTTPS is required. Plain HTTP is accepted only for a server on the same machine, or with
  `-allow-http` on a test network.
- Readings go in batches of 200 with the agent version, host name and system. A network error, a
  server error or a "too many requests" answer is retried three times (after 2, 4 and 8 seconds,
  or the `Retry-After` delay); a refused token stops at once. A redirect is not followed, so that
  the token never leaves for another address: the agent reports it, with the address to give. In
  `run` mode and as a service, readings that could not be sent wait in the queue on disk (`-data`,
  by default the configuration folder of the user for `run`) and go with the next round.
- The platform answers with the number of readings accepted and refused, and why, and of those it
  ignored because the serial number of the printer is blacklisted: the agent prints it on the error
  output.

## What the vendor objects add

Checked against walks of real printers (October 2026):

- **Brother**: the Printer-MIB only says "some toner remaining". The maintenance records give the
  toner and drum life left in hundredths of a percent (codes 0x6F and 0x41); the supply then gets
  `levelState: known`, `remainingPercent` and `levelSource: brotherMaintenance`. Older models
  (HL-5350DN, HL-5380DN, HL-2250DN) only store one-byte status flags there, which are ignored.
- **HP**: `pageCounters` (`total`, `mono`, `color`), needed for cost per page billing. HP hides this
  branch from walks, so both objects are asked for directly. They are kept only when they add up to
  the Printer-MIB total (within 1 %), and when a printer without colour supplies shows no colour
  page; otherwise a warning explains why they were dropped.
- **Epson**: `pageCounters` too, from two counters of the Epson MIB, kept on the same conditions as
  HP. On an AM-C4000, copying one black page raised the first counter by one. The maintenance box
  and the cartridge serial numbers are only in that MIB as well, and are not read yet.
- **Kyocera** production models (TASKalfa 9002i) give no toner level at all, not even in their
  private MIB: only the `lowToner` error flag is left.

Strings that are not valid UTF-8 are read as Latin-1, or as CP850 when they contain bytes 0x80 to
0x9F ("Unit\x82 de fusion" on a Dell 2330dn is "Unité de fusion"), and printed as hex otherwise.

## Build

```
make test
make dist        # static binaries for macOS, Linux (amd64, arm64, arm for ARMv6 and later) and Windows in dist/
```

## License

Apache License 2.0, see [LICENSE](LICENSE).
