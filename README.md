# printagent

A small, read-only SNMP agent that finds network printers, reads their counters, supply levels and
status, and sends them to a print fleet monitoring platform.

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
  HTTPS POST carrying the token of the agent (see below).
- One static binary per platform, no runtime to install. Single external dependency:
  [gosnmp](https://github.com/gosnmp/gosnmp).

## Usage

```
printagent discover                                # scan the machine's own network(s)
printagent discover 192.168.1.0/24                 # find SNMP devices, flag printers
printagent read 192.168.1.50                       # read one printer, JSON on stdout
printagent scan -o reading.json 192.168.1.0/24     # discover, then read every printer
printagent read -replay walk.snmpwalk 192.168.1.50 # read from a recorded walk instead of a printer
printagent scan -server https://printhub.example.com 192.168.1.0/24   # read, then send
printagent run -server https://printhub.example.com 192.168.1.0/24    # read and send every 15 min
```

Options: `-community`, `-snmp-version 1|2c|3`, `-port`, `-timeout`, `-retries`, and for discovery
`-concurrency` (16), `-rate` (50 addresses per second), `-max-hosts` (1024) and `-probe-timeout`
(1 second). SNMPv3: `-v3-user`,
`-v3-level`, `-v3-auth`, `-v3-priv`, with passwords taken from `PRINTAGENT_V3_AUTH_PASS` and
`PRINTAGENT_V3_PRIV_PASS` so they never appear in the shell history.

Discovery probes the addresses that stayed silent a second time, at least 10 seconds after it
started: a printer in sleep mode can answer its first request too late, and that request wakes it
up. On a network with many empty addresses, discovery takes about twice as long (2 minutes for a
/22).

Requests wait 3 seconds by default. When a printer does not answer GETBULK in time (some Brother
models never do, some HP answer too slowly for large tables), the agent goes on with GETNEXT, one
object at a time, from where it stopped.

Replay files are Net-SNMP walks recorded with `snmpwalk -ObentU <printer> 1.3.6.1`. A replayed
reading is dated with the modification time of the file. Its address is the one given after the
file, or else the name of the folder when that is an IP address, as `releve-snmp.sh` stores its
walks. Without either, the reading is addressed `replay:<file>` and cannot be sent to the platform,
where it would replace the address of the printer.

A reading with no model, serial number or counter (the printer stopped answering, or the walk was
cut short) carries a warning saying it is incomplete.

## Sending readings to the platform

With `-server` (or `PRINTAGENT_SERVER`), `read` and `scan` post their readings to
`<server>/api/agent/v1/readings` instead of printing them (`-o` still writes the file), and `run`
does it in a loop every `-interval` (15 minutes by default), until stopped.

- The token of the agent, shown once when the agent is created in the platform (Parc, Agents,
  « Ajouter un agent »), is read from
  `PRINTAGENT_TOKEN` or from the file given by `-token-file`, never from the command line, where
  the shell history and the process list would show it.
- HTTPS is required. Plain HTTP is accepted only for a server on the same machine, or with
  `-allow-http` on a test network.
- Readings go in batches of 200 with the agent version, host name and system. A network error, a
  server error or a "too many requests" answer is retried three times (after 2, 4 and 8 seconds,
  or the `Retry-After` delay); a refused token stops at once. In `run` mode, readings that could
  not be sent are kept in memory (5,000 at most) and sent with the next round.
- The platform answers with the number of readings accepted and refused, and why: the agent prints
  it on the error output.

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
make dist        # static binaries for macOS, Linux (amd64, arm64, armv7) and Windows in dist/
```

## License

Apache License 2.0, see [LICENSE](LICENSE).
