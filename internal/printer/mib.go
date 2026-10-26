package printer

import "fmt"

const (
	oidSysDescr    = "1.3.6.1.2.1.1.1.0"
	oidSysObjectID = "1.3.6.1.2.1.1.2.0"
	oidSysUpTime   = "1.3.6.1.2.1.1.3.0"
	oidSysName     = "1.3.6.1.2.1.1.5.0"
	oidSysLocation = "1.3.6.1.2.1.1.6.0"

	oidHrDeviceType    = "1.3.6.1.2.1.25.3.2.1.2"
	oidHrDeviceDescr   = "1.3.6.1.2.1.25.3.2.1.3"
	oidHrDeviceStatus  = "1.3.6.1.2.1.25.3.2.1.5"
	oidHrPrinterStatus = "1.3.6.1.2.1.25.3.5.1.1"
	oidHrPrinterErrors = "1.3.6.1.2.1.25.3.5.1.2"
	oidHrDevicePrinter = ".1.3.6.1.2.1.25.3.1.5"

	OIDPrinterMIB       = "1.3.6.1.2.1.43"
	oidPrtSerial        = "1.3.6.1.2.1.43.5.1.1.17"
	oidPrtMarkerEntry   = "1.3.6.1.2.1.43.10.2.1"
	oidPrtSuppliesEntry = "1.3.6.1.2.1.43.11.1.1"
	oidPrtColorantEntry = "1.3.6.1.2.1.43.12.1.1"
)

// Codes from RFC 2790 (HOST-RESOURCES-MIB) and RFC 3805 / IANA-PRINTER-MIB (Printer-MIB).
var (
	deviceStatus = map[int64]string{1: "unknown", 2: "running", 3: "warning", 4: "testing", 5: "down"}

	printerStatus = map[int64]string{1: "other", 2: "unknown", 3: "idle", 4: "printing", 5: "warmup"}

	// Bit 0 is the most significant bit of the first octet of hrPrinterDetectedErrorState.
	errorBits = []string{
		"lowPaper", "noPaper", "lowToner", "noToner", "doorOpen", "jammed", "offline", "serviceRequested",
		"inputTrayMissing", "outputTrayMissing", "markerSupplyMissing", "outputNearFull", "outputFull",
		"inputTrayEmpty", "overduePreventMaint",
	}

	supplyClass = map[int64]string{1: "other", 3: "consumed", 4: "receptacle"}

	supplyType = map[int64]string{
		1: "other", 2: "unknown", 3: "toner", 4: "wasteToner", 5: "ink", 6: "inkCartridge", 7: "inkRibbon",
		8: "wasteInk", 9: "opc", 10: "developer", 11: "fuserOil", 12: "solidWax", 13: "ribbonWax",
		14: "wasteWax", 15: "fuser", 16: "coronaWire", 17: "fuserOilWick", 18: "cleanerUnit",
		19: "fuserCleaningPad", 20: "transferUnit", 21: "tonerCartridge", 22: "fuserOiler", 23: "water",
		24: "wasteWater", 25: "glueWaterAdditive", 26: "wastePaper", 27: "bindingSupply", 28: "bandingSupply",
		29: "stitchingWire", 30: "shrinkWrap", 31: "paperWrap", 32: "staples", 33: "inserts", 34: "covers",
		35: "matteToner", 36: "matteInk",
	}

	supplyUnit = map[int64]string{
		1: "other", 2: "unknown", 3: "tenThousandthsOfInches", 4: "micrometers", 7: "impressions", 8: "sheets",
		11: "hours", 12: "thousandthsOfOunces", 13: "tenthsOfGrams", 14: "hundrethsOfFluidOunces",
		15: "tenthsOfMilliliters", 16: "feet", 17: "meters", 18: "items", 19: "percent",
	}

	counterUnit = map[int64]string{
		3: "tenThousandthsOfInches", 4: "micrometers", 5: "characters", 6: "lines", 7: "impressions",
		8: "sheets", 9: "dotRow", 11: "hours", 16: "feet", 17: "meters",
	}
)

func label(codes map[int64]string, n int64) string {
	if s, ok := codes[n]; ok {
		return s
	}
	return fmt.Sprintf("code%d", n)
}

func decodeErrors(b []byte) []string {
	var out []string
	for i, name := range errorBits {
		byteIdx, bit := i/8, 7-i%8
		if byteIdx < len(b) && b[byteIdx]&(1<<bit) != 0 {
			out = append(out, name)
		}
	}
	return out
}
