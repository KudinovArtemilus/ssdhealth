package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"strings"
	"testing"
)

// attrs собирает таблицу из строк {id, value, worst, thresh, raw}.
func attrs(rows [][5]int64) []ataAttribute {
	t := make([]ataAttribute, 0, len(rows))
	for _, r := range rows {
		a := ataAttribute{ID: int(r[0]), Name: attrName(int(r[0])), Value: int(r[1]), Worst: int(r[2]), Thresh: int(r[3])}
		a.Raw.Value = r[4]
		t = append(t, a)
	}
	return t
}

// Реальные диски с завода (ssdhealth -v, 2026-11-25).
func factoryReport() Report {
	rpm, ssd := 5400, 0

	wd := &driveReport{ModelName: "WDC WD5000LPSX-22A6WT0", SerialNumber: "WD-WX00000000",
		FirmwareVersion: "01.01A01", RotationRate: &rpm}
	wd.Device.Name = "PhysicalDrive0"
	wd.UserCapacity.Bytes = 500107862016
	wd.ATAAttributes.Table = attrs([][5]int64{
		{1, 200, 200, 51, 0}, {3, 185, 183, 21, 1708}, {4, 100, 100, 0, 127}, {5, 200, 200, 140, 0},
		{7, 200, 200, 0, 0}, {9, 94, 94, 0, 4962}, {10, 100, 100, 0, 0}, {11, 100, 100, 0, 0},
		{12, 100, 100, 0, 111}, {192, 200, 200, 0, 64}, {193, 198, 198, 0, 7945}, {194, 94, 85, 0, 49},
		{196, 200, 200, 0, 0}, {197, 200, 200, 0, 0}, {198, 100, 253, 0, 0}, {199, 200, 200, 0, 0},
		{200, 100, 253, 0, 0},
	})
	fillFromATA(wd)

	ap := &driveReport{ModelName: "Apacer SM210 M280 SATA 256GB", SerialNumber: "000000000000",
		FirmwareVersion: "SFDM1D4K", RotationRate: &ssd}
	ap.Device.Name = "PhysicalDrive1"
	ap.UserCapacity.Bytes = 256060514304
	ap.ATAAttributes.Table = attrs([][5]int64{
		{5, 100, 100, 0, 0}, {9, 100, 100, 0, 47396}, {12, 100, 100, 0, 351}, {175, 100, 100, 0, 0},
		{176, 100, 100, 0, 0}, {177, 100, 100, 0, 1324}, {178, 100, 100, 0, 0}, {179, 100, 100, 0, 0},
		{180, 100, 100, 0, 2003}, {181, 100, 100, 0, 0}, {182, 100, 100, 0, 0}, {187, 100, 100, 0, 0},
		{194, 50, 50, 30, 304945102898}, {195, 100, 100, 50, 0}, {199, 100, 100, 0, 0},
		{238, 56, 56, 0, 196609324}, {239, 56, 56, 15, 44}, {241, 100, 100, 0, 303122500154},
		{242, 100, 100, 0, 19598962172},
	})
	fillFromATA(ap)

	return Report{
		Host: "ASUTP-PC", OS: "Windows 10 Pro, 22H2, сборка 19045, 64-bit",
		ScanTime: "2026-11-25 19:10", Program: programName,
		Disks: []DiskHealth{evaluateFrom(wd, "native"), evaluateFrom(ap, "native")},
	}
}

func TestFactoryNumbers(t *testing.T) {
	rep := factoryReport()
	wd, ap := rep.Disks[0], rep.Disks[1]

	if wd.Status != StatusOK || wd.PowerCycles != 111 || wd.UnsafeShutdowns != 64 || wd.TempWarnC != 50 {
		t.Fatalf("WD: %+v", wd)
	}
	if ap.LifeLeftPct != 56 || ap.PowerCycles != 351 || ap.ReadTB < 10 || ap.ReadTB > 10.1 {
		t.Fatalf("Apacer: life=%d cycles=%d read=%.2f", ap.LifeLeftPct, ap.PowerCycles, ap.ReadTB)
	}
	// 46% до порога 10% при скорости 44% за 47396 ч ≈ 5,66 лет
	if ap.YearsLeft < 5.5 || ap.YearsLeft > 5.8 {
		t.Fatalf("years left = %.2f", ap.YearsLeft)
	}
	// 155,2 ТБ за 1975 суток ≈ 79 ГБ/сутки
	if ap.WrittenGBPerDay < 75 || ap.WrittenGBPerDay > 82 {
		t.Fatalf("GB/day = %.1f", ap.WrittenGBPerDay)
	}
}

func TestAttrRu(t *testing.T) {
	ap := factoryReport().Disks[1]
	got := map[int]string{}
	for _, a := range ap.Attributes {
		got[a.ID] = a.NameRu
	}
	if got[5] != "Переназначенные сектора" || got[239] != "Остаток ресурса, %" ||
		got[177] != "Среднее число стираний (RAW)" || got[180] != "Атрибут производителя" {
		t.Fatalf("got %v", got)
	}
	// У Samsung тот же 177 — это остаток ресурса.
	if n := attrRu("Samsung SSD 860 EVO", 177); n != "Остаток ресурса (по стираниям)" {
		t.Fatalf("Samsung 177 = %q", n)
	}
}

func TestRawText(t *testing.T) {
	rep := factoryReport()
	find := func(d DiskHealth, id int) ataAttribute {
		for _, a := range d.Attributes {
			if a.ID == id {
				return a
			}
		}
		t.Fatalf("нет атрибута %d", id)
		return ataAttribute{}
	}
	cases := []struct {
		d    DiskHealth
		id   int
		want string
	}{
		{rep.Disks[0], 194, "49 °C"},
		{rep.Disks[0], 9, "4962 ч"},
		{rep.Disks[0], 3, "1708 мс"},
		{rep.Disks[1], 194, "50 °C (мин 37, макс 71)"}, // 0x47_0025_0032
		{rep.Disks[1], 241, "155.2 ТБ"},
	}
	for _, c := range cases {
		if got := rawText(find(c.d, c.id)); got != c.want {
			t.Errorf("атрибут %d: %q, ждали %q", c.id, got, c.want)
		}
	}
	// Без порога полосы нет; WORST 253 не ломает шкалу.
	if b := attrBar(find(rep.Disks[0], 198)); b.Class != "none" {
		t.Errorf("198 без порога: %+v", b)
	}
	if worstText(253) != "—" {
		t.Error("253 должно быть —")
	}
}

func TestRenderHTML(t *testing.T) {
	rep := factoryReport()
	var buf bytes.Buffer
	if err := reportTmpl.Execute(&buf, rep); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	for _, want := range []string{"ASUTP-PC", "Apacer SM210", "56%", "stroke-dasharray", "Прогноз до 10%", "Состояние", "Нестабильные сектора", "Порог отказа", "Запас до отказа"} {
		if !strings.Contains(html, want) {
			t.Errorf("в HTML нет %q", want)
		}
	}
	// DEMO_HTML=путь go test -run TestRenderHTML — сохранить страницу для просмотра.
	if p := os.Getenv("DEMO_HTML"); p != "" {
		if err := writeHTML(p, rep); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIdentifySpeedAndTrim(t *testing.T) {
	b := fakeIdentify("X", 1)
	binary.LittleEndian.PutUint16(b[76*2:], 0b1110) // Gen1..Gen3
	binary.LittleEndian.PutUint16(b[77*2:], 2<<1)   // сейчас Gen2
	binary.LittleEndian.PutUint16(b[169*2:], 1)     // TRIM
	info, _ := parseIdentify(b)
	if info.SpeedMax != "6.0 Gb/s" || info.SpeedCurrent != "3.0 Gb/s" || !info.Trim {
		t.Fatalf("got %+v", info)
	}

	r := &driveReport{RotationRate: info.RotationRate}
	r.InterfaceSpeed.Max.String, r.InterfaceSpeed.Current.String = info.SpeedMax, info.SpeedCurrent
	r.ATAAttributes.Table = attrs([][5]int64{{231, 90, 90, 0, 90}})
	h := evaluate(r)
	if h.Status != StatusOK || len(h.Findings) != 1 || h.Findings[0].Status != StatusInfo {
		t.Fatalf("ИНФО не должно менять статус: %+v", h)
	}
}
