# printagent

A small, read-only SNMP agent that finds network printers, reads their counters, supply levels and
status, and sends them to a print fleet monitoring platform.

## What it can and cannot do

- It only sends SNMP GET, GETNEXT and GETBULK requests. There is no write (SET) operation in the code.
- It can only query three standard subtrees and three single vendor objects, enforced before any
  packet is sent ([allowlist.go](internal/snmp/allowlist.go)):
  - `1.3.6.1.2.1.1` system (description, name, location, uptime)
  - `1.3.6.1.2.1.25.3` HOST-RESOURCES-MIB devices (printer model, status, error flags)
  - `1.3.6.1.2.1.43` Printer-MIB (serial number, counters, supplies, colorants)
  - `1.3.6.1.4.1.2435.2.3.9.4.2.1.5.5.8.0` Brother maintenance records (toner and drum life left),
    asked only of Brother printers
  - `1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.6.0` and `.7.0` HP black and colour page counts, asked only of
    HP printers
- It never reads `sysContact`, print jobs, user names or anything outside printers.
- One static binary per platform, no runtime to install. Single external dependency:
  [gosnmp](https://github.com/gosnmp/gosnmp).

## Usage

```
printagent discover                                # scan the machine's own network(s)
printagent discover 192.168.1.0/24                 # find SNMP devices, flag printers
printagent read 192.168.1.50                       # read one printer, JSON on stdout
printagent scan -o reading.json 192.168.1.0/24     # discover, then read every printer
printagent read -replay walk.snmpwalk              # read from a recorded walk instead of a printer
```

Options: `-community`, `-snmp-version 1|2c|3`, `-port`, `-timeout`, `-retries`, and for discovery
`-concurrency` (16), `-rate` (50 addresses per second) and `-max-hosts` (1024). SNMPv3: `-v3-user`,
`-v3-level`, `-v3-auth`, `-v3-priv`, with passwords taken from `PRINTAGENT_V3_AUTH_PASS` and
`PRINTAGENT_V3_PRIV_PASS` so they never appear in the shell history.

Requests wait 3 seconds by default. When a printer does not answer GETBULK in time (some Brother
models never do, some HP answer too slowly for large tables), the agent goes on with GETNEXT, one
object at a time, from where it stopped.

Replay files are Net-SNMP walks recorded with `snmpwalk -ObentU <printer> 1.3.6.1`.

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
- **Kyocera** production models (TASKalfa 9002i) give no toner level at all, not even in their
  private MIB: only the `lowToner` error flag is left.

Strings that are not valid UTF-8 are read as Latin-1, or as CP850 when they contain bytes 0x80 to
0x9F ("Unit\x82 de fusion" on a Dell 2330dn is "Unité de fusion"), and printed as hex otherwise.

## Build

```
make test
make dist        # static binaries for macOS, Linux (amd64, arm64, armv7) and Windows in dist/
```

## License

Apache License 2.0, see [LICENSE](LICENSE).
