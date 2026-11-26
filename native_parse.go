package main

// Разбор "сырых" байтов, которые возвращает Windows. Здесь нет системных
// вызовов — только encoding/binary, поэтому файл собирается на любой ОС
// и покрыт тестами (native_parse_test.go).

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// nativeDrive — результат прямого чтения одного \\.\PhysicalDriveN.
// Report может быть заполнен частично (модель, объём), даже если Err != nil.
type nativeDrive struct {
	Index  int
	Report *driveReport
	Err    error
}

// STORAGE_BUS_TYPE из winioctl.h (только то, что нам нужно).
const (
	busTypeAta  = 0x03
	busTypeUsb  = 0x07
	busTypeRAID = 0x08
	busTypeSata = 0x0B
	busTypeNvme = 0x11
)

// ---------- STORAGE_DEVICE_DESCRIPTOR ----------

type deviceDescriptor struct {
	BusType  uint32
	Vendor   string
	Product  string
	Revision string
	Serial   string
}

// Раскладка STORAGE_DEVICE_DESCRIPTOR (смещения в байтах):
//
//	0  Version   4  Size   8 DeviceType  9 Modifier  10 Removable  11 CmdQueueing
//	12 VendorIdOffset  16 ProductIdOffset  20 ProductRevisionOffset
//	24 SerialNumberOffset  28 BusType  32 RawPropertiesLength
//
// Строки лежат в том же буфере, *Offset указывает на начало C-строки (0 = нет).
func parseDeviceDescriptor(b []byte) (deviceDescriptor, error) {
	if len(b) < 36 {
		return deviceDescriptor{}, fmt.Errorf("короткий STORAGE_DEVICE_DESCRIPTOR: %d байт", len(b))
	}
	le := binary.LittleEndian
	return deviceDescriptor{
		BusType:  le.Uint32(b[28:]),
		Vendor:   cString(b, le.Uint32(b[12:])),
		Product:  cString(b, le.Uint32(b[16:])),
		Revision: cString(b, le.Uint32(b[20:])),
		Serial:   cString(b, le.Uint32(b[24:])),
	}, nil
}

// cString читает строку, оканчивающуюся нулём, начиная с off.
func cString(b []byte, off uint32) string {
	if off == 0 || int(off) >= len(b) {
		return ""
	}
	s := b[off:]
	if i := indexByte(s, 0); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(string(s))
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// ---------- ATA IDENTIFY DEVICE (512 байт = 256 слов) ----------

type identifyInfo struct {
	Model        string
	Serial       string
	Firmware     string
	RotationRate *int // 0 = SSD, >0 = об/мин, nil = не сообщается
	SmartEnabled bool
	SpeedMax     string // "6.0 Gb/s" или "" если диск не сообщает
	SpeedCurrent string
	Trim         bool
}

var sataGenSpeed = map[int]string{1: "1.5 Gb/s", 2: "3.0 Gb/s", 3: "6.0 Gb/s"}

// В ATA-строках байты внутри каждого 16-битного слова переставлены:
// "aSsmnu g" → "Samsung ". Поэтому меняем местами пары.
func ataString(b []byte) string {
	out := make([]byte, len(b))
	for i := 0; i+1 < len(b); i += 2 {
		out[i], out[i+1] = b[i+1], b[i]
	}
	return strings.TrimSpace(string(out))
}

func parseIdentify(b []byte) (identifyInfo, error) {
	if len(b) < 512 {
		return identifyInfo{}, fmt.Errorf("короткий IDENTIFY: %d байт", len(b))
	}
	word := func(n int) uint16 { return binary.LittleEndian.Uint16(b[n*2:]) }

	info := identifyInfo{
		Serial:   ataString(b[10*2 : 20*2]), // слова 10–19
		Firmware: ataString(b[23*2 : 27*2]), // слова 23–26
		Model:    ataString(b[27*2 : 47*2]), // слова 27–46
		// слово 82 бит 0 — SMART поддерживается, слово 85 бит 0 — включён
		SmartEnabled: word(82)&1 == 1 && word(85)&1 == 1,
	}

	// Слово 76 — какие поколения SATA умеет диск (биты 1..3 = Gen1..Gen3),
	// слово 77 биты 3:1 — на каком поколении работает сейчас (ACS-3+).
	if w76 := word(76); w76 != 0 && w76 != 0xFFFF {
		for gen := 3; gen >= 1; gen-- {
			if w76&(1<<uint(gen)) != 0 {
				info.SpeedMax = sataGenSpeed[gen]
				break
			}
		}
		info.SpeedCurrent = sataGenSpeed[int(word(77)>>1)&0x7]
	}

	// Слово 169 бит 0 — поддержка TRIM (DATA SET MANAGEMENT).
	info.Trim = word(169)&1 == 1

	// Слово 217 — Nominal Media Rotation Rate: 1 = не вращается (SSD),
	// 0x0401..0xFFFE = обороты в минуту, 0 = не сообщается.
	switch rr := word(217); {
	case rr == 1:
		zero := 0
		info.RotationRate = &zero
	case rr >= 0x0401 && rr <= 0xFFFE:
		rpm := int(rr)
		info.RotationRate = &rpm
	}
	return info, nil
}

// ---------- SMART READ DATA / READ THRESHOLDS ----------

// Обе структуры: 2 байта версии, затем 30 записей по 12 байт.
// Атрибут:  [0]=ID [1:3]=флаги [3]=VALUE [4]=WORST [5:11]=RAW (48 бит) [11]=резерв
// Порог:    [0]=ID [1]=THRESHOLD [2:12]=резерв
const (
	smartEntries   = 30
	smartEntrySize = 12
	smartTableOff  = 2
)

func parseSmartAttributes(data, thresholds []byte) []ataAttribute {
	thr := map[int]int{}
	if len(thresholds) >= smartTableOff+smartEntries*smartEntrySize {
		for i := 0; i < smartEntries; i++ {
			e := thresholds[smartTableOff+i*smartEntrySize:]
			if e[0] != 0 {
				thr[int(e[0])] = int(e[1])
			}
		}
	}

	var table []ataAttribute
	if len(data) < smartTableOff+smartEntries*smartEntrySize {
		return table
	}
	for i := 0; i < smartEntries; i++ {
		e := data[smartTableOff+i*smartEntrySize:]
		id := int(e[0])
		if id == 0 {
			continue // пустой слот
		}
		var raw int64
		for j := 5; j >= 0; j-- { // 6 байт little-endian
			raw = raw<<8 | int64(e[5+j])
		}
		a := ataAttribute{
			ID:     id,
			Name:   attrName(id),
			Value:  int(e[3]),
			Worst:  int(e[4]),
			Thresh: thr[id],
		}
		a.Raw.Value = raw
		table = append(table, a)
	}
	return table
}

// fillFromATA вытаскивает температуру и наработку из атрибутов —
// smartctl делает то же самое, только знает больше вариантов.
func fillFromATA(r *driveReport) {
	for _, a := range r.ATAAttributes.Table {
		switch a.ID {
		case 9: // Power_On_Hours — у части моделей в старших байтах мусор
			r.PowerOnTime.Hours = int(a.Raw.Value & 0xFFFFFFFF)
		case 12: // Power_Cycle_Count
			r.PowerCycleCount = int(a.Raw.Value & 0xFFFFFFFF)
		case 194: // Temperature_Celsius — младший байт
			r.Temperature.Current = int(a.Raw.Value & 0xFF)
		case 190: // Airflow_Temperature — если 194 нет
			if r.Temperature.Current == 0 {
				r.Temperature.Current = int(a.Raw.Value & 0xFF)
			}
		}
	}
}

// ---------- NVMe SMART / Health Information (Log Page 0x02, 512 байт) ----------

// Смещения по спецификации NVMe. 128-битные счётчики читаем по младшим
// 64 битам — переполнить их на реальном диске невозможно.
func parseNVMeHealth(b []byte) (*nvmeHealthLog, error) {
	if len(b) < 200 {
		return nil, fmt.Errorf("короткий NVMe health log: %d байт", len(b))
	}
	le := binary.LittleEndian
	u64 := func(off int) int64 { return int64(le.Uint64(b[off:])) }

	kelvin := int(le.Uint16(b[1:]))
	temp := 0
	if kelvin > 0 {
		temp = kelvin - 273
	}
	return &nvmeHealthLog{
		CriticalWarning:         int(b[0]),
		Temperature:             temp,
		AvailableSpare:          int(b[3]),
		AvailableSpareThreshold: int(b[4]),
		PercentageUsed:          int(b[5]),
		DataUnitsRead:           u64(32),
		DataUnitsWritten:        u64(48),
		PowerCycles:             u64(112),
		PowerOnHours:            int(u64(128)),
		UnsafeShutdowns:         u64(144),
		MediaErrors:             u64(160),
		WarningTempMinutes:      int(le.Uint32(b[192:])),
		CriticalTempMinutes:     int(le.Uint32(b[196:])),
	}, nil
}
