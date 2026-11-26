package main

// ---- То, что отдаёт smartctl -j (берём только нужные поля) ----

// scanResult — вывод `smartctl --scan-open -j`.
type scanResult struct {
	Devices []scanDevice `json:"devices"`
}

type scanDevice struct {
	Name     string `json:"name"`     // "/dev/sda", "/dev/nvme0"
	Type     string `json:"type"`     // "ata", "nvme", "sat", ...
	Protocol string `json:"protocol"` // "ATA", "NVMe", "SCSI"
}

// driveReport — сырые данные о диске в одном формате для обоих источников:
// его заполняет и наш прямой ридер (native_windows.go), и smartctl -j -a
// (через JSON-теги). health.go работает только с ним и не знает, откуда данные.
type driveReport struct {
	Smartctl struct {
		ExitStatus int `json:"exit_status"`
		Messages   []struct {
			String   string `json:"string"`
			Severity string `json:"severity"`
		} `json:"messages"`
	} `json:"smartctl"`

	Device struct {
		Name     string `json:"name"`
		Protocol string `json:"protocol"`
	} `json:"device"`

	ModelName       string `json:"model_name"`
	SerialNumber    string `json:"serial_number"`
	FirmwareVersion string `json:"firmware_version"`
	UserCapacity    struct {
		Bytes int64 `json:"bytes"`
	} `json:"user_capacity"`

	// 0 у SSD, >0 (например 7200) у HDD. Указатель — чтобы отличить "нет поля" от 0.
	RotationRate *int `json:"rotation_rate"`

	SmartStatus *struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`

	Temperature struct {
		Current int `json:"current"`
	} `json:"temperature"`

	PowerOnTime struct {
		Hours int `json:"hours"`
	} `json:"power_on_time"`

	PowerCycleCount int `json:"power_cycle_count"`

	// Скорость интерфейса SATA: максимальная (что умеет диск) и текущая
	// (о чём договорился с контроллером). Строки вида "6.0 Gb/s".
	InterfaceSpeed struct {
		Max struct {
			String string `json:"string"`
		} `json:"max"`
		Current struct {
			String string `json:"string"`
		} `json:"current"`
	} `json:"interface_speed"`

	Trim *trimInfo `json:"trim"` // nil = неизвестно

	ATAAttributes struct {
		Table []ataAttribute `json:"table"`
	} `json:"ata_smart_attributes"`

	NVMeLog *nvmeHealthLog `json:"nvme_smart_health_information_log"`
}

type trimInfo struct {
	Supported bool `json:"supported"`
}

type ataAttribute struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Value  int    `json:"value"` // нормализованное значение (обычно 100 → 0)
	Worst  int    `json:"worst"`
	Thresh int    `json:"thresh"`            // порог производителя
	NameRu string `json:"name_ru,omitempty"` // заполняем сами (attrnames.go)
	Raw    struct {
		Value int64 `json:"value"`
	} `json:"raw"`
}

type nvmeHealthLog struct {
	CriticalWarning         int   `json:"critical_warning"`
	Temperature             int   `json:"temperature"`
	AvailableSpare          int   `json:"available_spare"`
	AvailableSpareThreshold int   `json:"available_spare_threshold"`
	PercentageUsed          int   `json:"percentage_used"`
	DataUnitsRead           int64 `json:"data_units_read"`    // единица = 512 000 байт
	DataUnitsWritten        int64 `json:"data_units_written"` // единица = 512 000 байт
	PowerCycles             int64 `json:"power_cycles"`
	MediaErrors             int64 `json:"media_errors"`
	UnsafeShutdowns         int64 `json:"unsafe_shutdowns"`
	PowerOnHours            int   `json:"power_on_hours"`
	WarningTempMinutes      int   `json:"warning_temp_time"`  // минут выше порога предупреждения
	CriticalTempMinutes     int   `json:"critical_comp_time"` // минут выше критического порога
}

// ---- Наш собственный результат (его же отдаём в JSON) ----

type Status string

const (
	StatusOK      Status = "OK"
	StatusWarning Status = "ВНИМАНИЕ"
	StatusReplace Status = "ЗАМЕНА"
	StatusUnknown Status = "НЕИЗВЕСТНО"
	StatusInfo    Status = "ИНФО" // заметка, общий статус не меняет
)

// severity — чтобы выбирать "худший" статус.
func (s Status) severity() int {
	switch s {
	case StatusOK, StatusInfo:
		return 0
	case StatusUnknown:
		return 1
	case StatusWarning:
		return 2
	case StatusReplace:
		return 3
	}
	return 1
}

type Finding struct {
	Status  Status `json:"status"`
	Message string `json:"message"`
}

type DiskHealth struct {
	Device      string    `json:"device"`
	Kind        string    `json:"kind"` // "NVMe SSD", "SATA SSD", "HDD", "?"
	Model       string    `json:"model"`
	Serial      string    `json:"serial"`
	Firmware    string    `json:"firmware"`
	CapacityGB  float64   `json:"capacity_gb"`
	TempC       int       `json:"temp_c"`
	PowerOnH    int       `json:"power_on_hours"`
	WrittenTB   float64   `json:"written_tb,omitempty"`
	ReadTB      float64   `json:"read_tb,omitempty"`
	LifeLeftPct int       `json:"life_left_pct"` // -1 = не удалось определить
	HealthPct   int       `json:"health_pct"`    // "Состояние": 100 − штрафы за дефекты (без износа), -1 = нет данных
	Status      Status    `json:"status"`
	Source      string    `json:"source"` // "native" или "smartctl"
	Findings    []Finding `json:"findings"`

	PowerCycles     int64 `json:"power_cycles,omitempty"`
	UnsafeShutdowns int64 `json:"unsafe_shutdowns,omitempty"` // NVMe / SATA 174 / HDD 192

	// Прогноз: сколько лет до 10% ресурса при текущей нагрузке. -1 = нельзя оценить.
	YearsLeft float64 `json:"years_left"`
	// Средняя запись в сутки за всё время работы, ГБ.
	WrittenGBPerDay float64 `json:"written_gb_per_day,omitempty"`

	InterfaceMax     string `json:"interface_max,omitempty"`
	InterfaceCurrent string `json:"interface_current,omitempty"`
	Trim             *bool  `json:"trim,omitempty"`

	TempWarnC int `json:"temp_warn_c"` // порог температуры для этого типа диска

	// Сырые SMART-атрибуты (SATA/HDD). В тексте печатаются только с -v.
	Attributes []ataAttribute `json:"attributes,omitempty"`
}

// Report — один запуск программы на одном ПК. Это и JSON (-json), и данные для HTML.
type Report struct {
	Host     string       `json:"host"`
	OS       string       `json:"os"`
	ScanTime string       `json:"scan_time"`
	Program  string       `json:"program"`
	Disks    []DiskHealth `json:"disks"`
}
