package main

import (
	"encoding/binary"
	"testing"
)

// putATAString кладёт строку в формате ATA (байты в словах переставлены).
func putATAString(b []byte, s string) {
	padded := make([]byte, len(b))
	for i := range padded {
		padded[i] = ' '
	}
	copy(padded, s)
	for i := 0; i+1 < len(b); i += 2 {
		b[i], b[i+1] = padded[i+1], padded[i]
	}
}

func fakeIdentify(model string, rotation uint16) []byte {
	b := make([]byte, 512)
	putATAString(b[20:40], "S3Z9NB0K123456")
	putATAString(b[46:54], "RVT04B6Q")
	putATAString(b[54:94], model)
	binary.LittleEndian.PutUint16(b[82*2:], 1) // SMART supported
	binary.LittleEndian.PutUint16(b[85*2:], 1) // SMART enabled
	binary.LittleEndian.PutUint16(b[217*2:], rotation)
	return b
}

type fakeAttr struct {
	id, value, thresh int
	raw               int64
}

func fakeSmart(attrs []fakeAttr) (data, thr []byte) {
	data, thr = make([]byte, 512), make([]byte, 512)
	for i, a := range attrs {
		e := data[2+i*12:]
		e[0], e[3], e[4] = byte(a.id), byte(a.value), byte(a.value)
		for j := 0; j < 6; j++ {
			e[5+j] = byte(a.raw >> (8 * j))
		}
		t := thr[2+i*12:]
		t[0], t[1] = byte(a.id), byte(a.thresh)
	}
	return
}

func TestParseIdentify(t *testing.T) {
	info, err := parseIdentify(fakeIdentify("Samsung SSD 860 EVO 250GB", 1))
	if err != nil {
		t.Fatal(err)
	}
	if info.Model != "Samsung SSD 860 EVO 250GB" || info.Serial != "S3Z9NB0K123456" || info.Firmware != "RVT04B6Q" {
		t.Fatalf("got %+v", info)
	}
	if info.RotationRate == nil || *info.RotationRate != 0 || !info.SmartEnabled {
		t.Fatalf("rotation/smart: %+v", info)
	}

	hdd, _ := parseIdentify(fakeIdentify("WDC WD10EZEX", 7200))
	if hdd.RotationRate == nil || *hdd.RotationRate != 7200 {
		t.Fatalf("hdd rotation: %v", hdd.RotationRate)
	}
}

func TestNativeSATAEndToEnd(t *testing.T) {
	data, thr := fakeSmart([]fakeAttr{
		{id: 5, value: 100, thresh: 10, raw: 0},
		{id: 9, value: 95, thresh: 0, raw: 0x0000_1234_0000_5DC0}, // мусор в старших байтах
		{id: 177, value: 88, thresh: 0, raw: 120},
		{id: 194, value: 64, thresh: 0, raw: 0x0000_2D00_1A24}, // 0x24 = 36°C
	})
	info, _ := parseIdentify(fakeIdentify("Samsung SSD 860 EVO 250GB", 1))

	r := &driveReport{ModelName: info.Model, RotationRate: info.RotationRate}
	r.Device.Name = "PhysicalDrive0"
	r.ATAAttributes.Table = parseSmartAttributes(data, thr)
	fillFromATA(r)

	if len(r.ATAAttributes.Table) != 4 {
		t.Fatalf("attrs: %+v", r.ATAAttributes.Table)
	}
	if r.Temperature.Current != 36 || r.PowerOnTime.Hours != 0x5DC0 {
		t.Fatalf("temp=%d poh=%d", r.Temperature.Current, r.PowerOnTime.Hours)
	}

	h := evaluate(r)
	if h.Kind != "SATA SSD" || h.LifeLeftPct != 88 || h.Status != StatusOK {
		t.Fatalf("got %+v", h)
	}
}

func TestNativeThresholdExceeded(t *testing.T) {
	data, thr := fakeSmart([]fakeAttr{{id: 231, value: 3, thresh: 10, raw: 3}})
	zero := 0
	r := &driveReport{RotationRate: &zero}
	r.ATAAttributes.Table = parseSmartAttributes(data, thr)
	h := evaluate(r)
	if h.Status != StatusReplace {
		t.Fatalf("status = %s, findings = %v", h.Status, h.Findings)
	}
}

func TestParseNVMeHealth(t *testing.T) {
	b := make([]byte, 512)
	b[0] = 0                                        // critical warning
	binary.LittleEndian.PutUint16(b[1:], 273+44)    // 44°C в кельвинах
	b[3], b[4], b[5] = 100, 10, 7                   // spare, threshold, used
	binary.LittleEndian.PutUint64(b[48:], 40000000) // data units written
	binary.LittleEndian.PutUint64(b[128:], 12034)   // power on hours
	binary.LittleEndian.PutUint64(b[160:], 2)       // media errors

	l, err := parseNVMeHealth(b)
	if err != nil {
		t.Fatal(err)
	}
	if l.Temperature != 44 || l.PercentageUsed != 7 || l.PowerOnHours != 12034 || l.MediaErrors != 2 {
		t.Fatalf("got %+v", l)
	}

	h := evaluate(&driveReport{NVMeLog: l})
	if h.LifeLeftPct != 93 || h.Status != StatusWarning { // media errors → внимание
		t.Fatalf("got %+v", h)
	}
}

func TestParseDeviceDescriptor(t *testing.T) {
	b := make([]byte, 128)
	le := binary.LittleEndian
	le.PutUint32(b[16:], 40) // ProductIdOffset
	le.PutUint32(b[20:], 80) // ProductRevisionOffset
	le.PutUint32(b[24:], 96) // SerialNumberOffset
	le.PutUint32(b[28:], busTypeNvme)
	copy(b[40:], "Samsung SSD 970 EVO Plus 500GB\x00")
	copy(b[80:], "2B2QEXM7\x00")
	copy(b[96:], "S4EVNX0N123456\x00")

	d, err := parseDeviceDescriptor(b)
	if err != nil {
		t.Fatal(err)
	}
	if d.BusType != busTypeNvme || d.Product != "Samsung SSD 970 EVO Plus 500GB" ||
		d.Revision != "2B2QEXM7" || d.Serial != "S4EVNX0N123456" || d.Vendor != "" {
		t.Fatalf("got %+v", d)
	}
}
