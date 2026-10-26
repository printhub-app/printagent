# printagent

A small, read-only SNMP agent that finds network printers, reads their counters, supply levels and
status, and sends them to a print fleet monitoring platform.

## What it can and cannot do

- It only sends SNMP GET, GETNEXT and GETBULK requests. There is no write (SET) operation in the code.
- It can only query three subtrees, enforced before any packet is sent
  ([allowlist.go](internal/snmp/allowlist.go)):
  - `1.3.6.1.2.1.1` system (description, name, location, uptime)
  - `1.3.6.1.2.1.25.3` HOST-RESOURCES-MIB devices (printer model, status, error flags)
  - `1.3.6.1.2.1.43` Printer-MIB (serial number, counters, supplies, colorants)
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

Replay files are Net-SNMP walks recorded with `snmpwalk -ObentU <printer> 1.3.6.1`.

## Build

```
make test
make dist        # static binaries for macOS, Linux (amd64, arm64, armv7) and Windows in dist/
```

## License

Apache License 2.0, see [LICENSE](LICENSE).
