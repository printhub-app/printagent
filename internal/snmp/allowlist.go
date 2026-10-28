package snmp

import (
	"errors"
	"fmt"
	"strings"
)

// The agent can only query these subtrees: a request for anything else is refused before a
// packet leaves the machine, so this list is the full extent of what the agent can read.
var allowed = []string{
	"1.3.6.1.2.1.1",    // system: description, name, location, uptime
	"1.3.6.1.2.1.25.3", // HOST-RESOURCES-MIB hrDevice: printer model, status, error flags
	"1.3.6.1.2.1.43",   // Printer-MIB: serial number, counters, supplies, colorants

	// Single vendor objects, where the Printer-MIB falls short (see printer/vendor.go).
	"1.3.6.1.4.1.2435.2.3.9.4.2.1.5.5.8.0", // Brother brInfoMaintenance: toner and drum life left
	"1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.6.0", // HP print engine: black pages
	"1.3.6.1.4.1.11.2.3.9.4.2.1.4.1.2.7.0", // HP print engine: colour pages
	"1.3.6.1.4.1.1248.1.2.2.27.1.1.3.1.1",  // Epson: black and white pages
	"1.3.6.1.4.1.1248.1.2.2.27.1.1.4.1.1",  // Epson: colour pages
}

var ErrNotAllowed = errors.New("OID outside the allowed subtrees")

func Allowed(oid string) bool {
	o := strings.TrimPrefix(oid, ".")
	for _, root := range allowed {
		if o == root || strings.HasPrefix(o, root+".") {
			return true
		}
	}
	return false
}

func check(oids ...string) error {
	for _, o := range oids {
		if !Allowed(o) {
			return fmt.Errorf("%w: %s", ErrNotAllowed, o)
		}
	}
	return nil
}
