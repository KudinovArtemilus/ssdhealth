package main

import "testing"

// Урезанные, но реалистичные ответы smartctl -j -a.

const nvmeHealthy = `{
  "smartctl": {"exit_status": 0},
  "device": {"name": "/dev/nvme0", "protocol": "NVMe"},
  "model_name": "Samsung SSD 970 EVO Plus 500GB",
  "serial_number": "S4EVNX0N123456",
  "user_capacity": {"bytes": 500107862016},
  "smart_status": {"passed": true},
  "temperature": {"current": 41},
  "power_on_time": {"hours": 12034},
  "nvme_smart_health_information_log": {
    "critical_warning": 0, "temperature": 41,
    "available_spare": 100, "available_spare_threshold": 10,
    "percentage_used": 7, "data_units_written": 40000000,
    "media_errors": 0, "power_on_hours": 12034
  }
}`

const sataWorn = `{
  "smartctl": {"exit_status": 4},
  "device": {"name": "/dev/sda", "protocol": "ATA"},
  "model_name": "KINGSTON SA400S37240G",
  "rotation_rate": 0,
  "smart_status": {"passed": true},
  "temperature": {"current": 35},
  "power_on_time": {"hours": 30000},
  "ata_smart_attributes": {"table": [
    {"id": 5,   "name": "Reallocated_Sector_Ct", "value": 100, "worst": 100, "thresh": 0, "raw": {"value": 12}},
    {"id": 199, "name": "UDMA_CRC_Error_Count",  "value": 100, "worst": 100, "thresh": 0, "raw": {"value": 0}},
    {"id": 231, "name": "SSD_Life_Left",         "value": 15,  "worst": 15,  "thresh": 0, "raw": {"value": 15}},
    {"id": 241, "name": "Total_LBAs_Written",    "value": 100, "worst": 100, "thresh": 0, "raw": {"value": 97656250000}}
  ]}
}`

const hdd = `{
  "smartctl": {"exit_status": 0},
  "device": {"name": "/dev/sdb", "protocol": "ATA"},
  "rotation_rate": 7200,
  "smart_status": {"passed": true},
  "ata_smart_attributes": {"table": [
    {"id": 5, "name": "Reallocated_Sector_Ct", "value": 100, "worst": 100, "thresh": 36, "raw": {"value": 0}}
  ]}
}`

func mustEval(t *testing.T, js string) DiskHealth {
	t.Helper()
	r, err := parseReport([]byte(js))
	if err != nil {
		t.Fatalf("parseReport: %v", err)
	}
	return evaluate(r)
}

func TestNVMeHealthy(t *testing.T) {
	h := mustEval(t, nvmeHealthy)
	if h.Kind != "NVMe SSD" || h.Status != StatusOK || h.LifeLeftPct != 93 {
		t.Fatalf("got kind=%s status=%s life=%d findings=%v", h.Kind, h.Status, h.LifeLeftPct, h.Findings)
	}
	if h.WrittenTB < 20 || h.WrittenTB > 21 { // 40e6 * 512000 = 20.48 ТБ
		t.Fatalf("written TB = %.2f", h.WrittenTB)
	}
}

func TestSATAWorn(t *testing.T) {
	h := mustEval(t, sataWorn)
	if h.Kind != "SATA SSD" || h.LifeLeftPct != 15 || h.Status != StatusWarning {
		t.Fatalf("got kind=%s status=%s life=%d findings=%v", h.Kind, h.Status, h.LifeLeftPct, h.Findings)
	}
	if len(h.Findings) != 2 { // переназначенные + ресурс заканчивается
		t.Fatalf("findings = %v", h.Findings)
	}
	if h.HealthPct != 88 { // состояние: 100 − 12 за переназначенные (износ не входит)
		t.Fatalf("health = %d", h.HealthPct)
	}
}

func TestHDDHealthy(t *testing.T) {
	h := mustEval(t, hdd)
	if h.Kind != "HDD" || h.LifeLeftPct != -1 || h.Status != StatusOK || h.HealthPct != 100 {
		t.Fatalf("got %+v", h)
	}
}

// Ноутбучный HDD: 49°C (ещё норма), 8 нестабильных секторов, 350 тыс. парковок.
const hddDegrading = `{
  "smartctl": {"exit_status": 0},
  "device": {"name": "/dev/sda", "protocol": "ATA"},
  "rotation_rate": 5400,
  "temperature": {"current": 49},
  "ata_smart_attributes": {"table": [
    {"id": 5,   "name": "Reallocated_Sector_Ct",  "value": 200, "worst": 200, "thresh": 140, "raw": {"value": 0}},
    {"id": 193, "name": "Load_Cycle_Count",       "value": 84,  "worst": 84,  "thresh": 0,   "raw": {"value": 350000}},
    {"id": 197, "name": "Current_Pending_Sector", "value": 200, "worst": 200, "thresh": 0,   "raw": {"value": 8}}
  ]}
}`

func TestHDDDegrading(t *testing.T) {
	h := mustEval(t, hddDegrading)
	// 100 − 8×2 (pending) − 10 (парковки) = 74
	if h.Status != StatusWarning || h.HealthPct != 74 || len(h.Findings) != 2 {
		t.Fatalf("got status=%s health=%d findings=%v", h.Status, h.HealthPct, h.Findings)
	}
}

func TestHDDHot(t *testing.T) {
	r, _ := parseReport([]byte(hddDegrading))
	r.Temperature.Current = 55
	r.ATAAttributes.Table = r.ATAAttributes.Table[:1]
	if h := evaluate(r); h.Status != StatusWarning || h.HealthPct != 100 {
		t.Fatalf("got %+v", h)
	}
}

func TestHDDManyReallocated(t *testing.T) {
	r, _ := parseReport([]byte(hdd))
	r.ATAAttributes.Table[0].Raw.Value = 150
	if h := evaluate(r); h.Status != StatusReplace || h.HealthPct != 70 {
		t.Fatalf("got status=%s health=%d", h.Status, h.HealthPct)
	}
}

func TestNVMeCriticalWarning(t *testing.T) {
	r, _ := parseReport([]byte(nvmeHealthy))
	r.NVMeLog.CriticalWarning = 0x04
	if h := evaluate(r); h.Status != StatusReplace || h.HealthPct != 10 {
		t.Fatalf("status = %s health = %d", h.Status, h.HealthPct)
	}
}

// Реальный Apacer SM210 256GB с завода (ssdhealth -v, 2026-11-25).
const apacerSM210 = `{
  "smartctl": {"exit_status": 0},
  "device": {"name": "PhysicalDrive1", "protocol": "ATA"},
  "model_name": "Apacer SM210 M280 SATA 256GB",
  "user_capacity": {"bytes": 256060514304},
  "rotation_rate": 0,
  "temperature": {"current": 50},
  "power_on_time": {"hours": 47396},
  "ata_smart_attributes": {"table": [
    {"id": 5,   "name": "Reallocated_Sector_Ct", "value": 100, "worst": 100, "thresh": 0,  "raw": {"value": 0}},
    {"id": 177, "name": "Wear_Leveling_Count",   "value": 100, "worst": 100, "thresh": 0,  "raw": {"value": 1324}},
    {"id": 194, "name": "Temperature_Celsius",   "value": 50,  "worst": 50,  "thresh": 30, "raw": {"value": 304945102898}},
    {"id": 238, "name": "Attr_238",              "value": 56,  "worst": 56,  "thresh": 0,  "raw": {"value": 196609324}},
    {"id": 239, "name": "Attr_239",              "value": 56,  "worst": 56,  "thresh": 15, "raw": {"value": 44}},
    {"id": 241, "name": "Total_LBAs_Written",    "value": 100, "worst": 100, "thresh": 0,  "raw": {"value": 303122494541}}
  ]}
}`

func TestApacerSM210(t *testing.T) {
	h := mustEval(t, apacerSM210)
	// ресурс 56% — износ; состояние 100% — дефектов нет. Это разные оценки.
	if h.LifeLeftPct != 56 || h.HealthPct != 100 || h.Status != StatusOK {
		t.Fatalf("got life=%d health=%d status=%s findings=%v", h.LifeLeftPct, h.HealthPct, h.Status, h.Findings)
	}
}

// Тот же диск, но модель неизвестна → сработает общий 177 = 100%,
// и проверка здравым смыслом должна заметить 600 перезаписей.
func TestSuspiciousWear(t *testing.T) {
	r, _ := parseReport([]byte(apacerSM210))
	r.ModelName = "NONAME SSD 256GB"
	h := evaluate(r)
	if h.LifeLeftPct != 100 || h.Status != StatusUnknown {
		t.Fatalf("got life=%d status=%s findings=%v", h.LifeLeftPct, h.Status, h.Findings)
	}
}
