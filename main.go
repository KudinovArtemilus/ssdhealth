package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const programName = "ssdhealth 0.4"

// verbose — флаг -v: печатать таблицу сырых атрибутов в консоль.
var verbose bool

// evaluateFrom — evaluate + пометка источника и сырые атрибуты
// (они нужны для HTML и JSON; в консоль печатаются только с -v).
func evaluateFrom(r *driveReport, source string) DiskHealth {
	h := evaluate(r)
	h.Source = source
	// Копия таблицы с русскими названиями (исходный отчёт не трогаем).
	h.Attributes = make([]ataAttribute, len(r.ATAAttributes.Table))
	for i, a := range r.ATAAttributes.Table {
		a.NameRu = attrRu(r.ModelName, a.ID)
		h.Attributes[i] = a
	}
	return h
}

func main() {
	smartctlPath := flag.String("smartctl", "", "путь к smartctl.exe — необязательно, используется как запасной путь")
	asJSON := flag.Bool("json", false, "вывод в JSON (для сбора с парка ПК)")
	flag.BoolVar(&verbose, "v", false, "показать сырые SMART-атрибуты (SATA/HDD)")
	htmlPath := flag.String("html", "", "сохранить HTML-отчёт с диаграммами (\"auto\" = имя по ПК и дате)")
	flag.Parse()

	// smartctl теперь необязателен: ищем его молча, ошибку показываем,
	// только если путь указали явно, а файла нет.
	smartctlBin, err := findSmartctl(*smartctlPath)
	if err != nil {
		if *smartctlPath != "" {
			fatal(err)
		}
		smartctlBin = ""
	}

	var results []DiskHealth
	drives, err := nativeScan()
	switch {
	case err == nil:
		results = checkNative(drives, smartctlBin)
	case smartctlBin != "":
		results, err = checkWithSmartctl(smartctlBin) // не Windows — только smartctl
		if err != nil {
			fatal(err)
		}
	default:
		fatal(err)
	}
	if len(results) == 0 {
		fatal(fmt.Errorf("диски не найдены — запустите от имени администратора"))
	}

	host, _ := os.Hostname()
	rep := Report{
		Host:     host,
		OS:       osName(),
		ScanTime: time.Now().Format("2006-01-02 15:04"),
		Program:  programName,
		Disks:    results,
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fatal(err)
		}
	} else {
		printText(rep)
	}

	if *htmlPath != "" {
		path := *htmlPath
		if path == "auto" {
			path = fmt.Sprintf("disks_%s_%s.html", host, time.Now().Format("2006-01-02_1504"))
		}
		if err := writeHTML(path, rep); err != nil {
			fatal(fmt.Errorf("HTML-отчёт: %w", err))
		}
		abs, _ := filepath.Abs(path)
		fmt.Fprintln(os.Stderr, "Отчёт сохранён:", abs)
		openInBrowser(abs)
	}

	// Код возврата = худший статус: удобно для скриптов и планировщика.
	worst := 0
	for _, r := range results {
		if s := r.Status.severity(); s > worst {
			worst = s
		}
	}
	os.Exit(worst)
}

// checkNative: сначала свой ридер, при неудаче — smartctl (если он есть).
func checkNative(drives []nativeDrive, smartctlBin string) []DiskHealth {
	results := make([]DiskHealth, 0, len(drives))
	for _, d := range drives {
		if d.Err == nil {
			h := evaluateFrom(d.Report, "native")
			results = append(results, h)
			continue
		}

		if smartctlBin != "" {
			r, err := readDevice(smartctlBin, scanDevice{Name: smartctlName(d.Index)})
			if err == nil {
				h := evaluateFrom(r, "smartctl")
				h.Device = d.Report.Device.Name
				results = append(results, h)
				continue
			}
		}

		// Не получилось ничем — показываем хотя бы то, что знаем.
		results = append(results, DiskHealth{
			Device:      d.Report.Device.Name,
			Kind:        "?",
			Model:       d.Report.ModelName,
			Serial:      d.Report.SerialNumber,
			CapacityGB:  float64(d.Report.UserCapacity.Bytes) / 1e9,
			LifeLeftPct: -1,
			HealthPct:   -1,
			Status:      StatusUnknown,
			Source:      "native",
			Findings:    []Finding{{StatusUnknown, d.Err.Error()}},
		})
	}
	return results
}

// smartctl в Windows: /dev/sda = PhysicalDrive0, /dev/sdb = PhysicalDrive1, ...
func smartctlName(index int) string {
	if index < 26 {
		return "/dev/sd" + string(rune('a'+index))
	}
	return fmt.Sprintf("/dev/pd%d", index)
}

// checkWithSmartctl — старый путь целиком через smartctl.
func checkWithSmartctl(bin string) ([]DiskHealth, error) {
	devices, err := scanDevices(bin)
	if err != nil {
		return nil, err
	}
	results := make([]DiskHealth, 0, len(devices))
	for _, d := range devices {
		r, err := readDevice(bin, d)
		if err != nil {
			results = append(results, DiskHealth{
				Device: d.Name, Kind: "?", LifeLeftPct: -1, HealthPct: -1, Status: StatusUnknown,
				Source: "smartctl", Findings: []Finding{{StatusUnknown, err.Error()}},
			})
			continue
		}
		h := evaluateFrom(r, "smartctl")
		results = append(results, h)
	}
	return results, nil
}

// openInBrowser открывает файл программой по умолчанию (только Windows).
func openInBrowser(path string) {
	if runtime.GOOS == "windows" {
		_ = exec.Command("cmd", "/c", "start", "", path).Start()
	}
}

func printText(rep Report) {
	fmt.Printf("%s · %s · %s\n", rep.Host, rep.OS, rep.ScanTime)
	for _, h := range rep.Disks {
		fmt.Println(strings.Repeat("=", 60))
		fmt.Printf("%s  [%s]  %s   (источник: %s)\n", h.Device, h.Kind, h.Status, h.Source)
		fmt.Printf("  Модель:      %s (s/n %s, fw %s)\n", h.Model, h.Serial, h.Firmware)
		fmt.Printf("  Объём:       %.0f ГБ\n", h.CapacityGB)
		if h.HealthPct >= 0 {
			fmt.Printf("  Состояние:   %d%% (дефекты и ошибки, без учёта износа)\n", h.HealthPct)
		}
		switch {
		case h.LifeLeftPct >= 0:
			fmt.Printf("  Ресурс:      %d%% осталось\n", h.LifeLeftPct)
		case h.Kind == "HDD":
			// у HDD нет "износа в процентах" — не печатаем
		default:
			fmt.Printf("  Ресурс:      не определён\n")
		}
		if h.WrittenTB > 0 {
			fmt.Printf("  Записано:    %.1f ТБ\n", h.WrittenTB)
		}
		if h.ReadTB > 0 {
			fmt.Printf("  Прочитано:   %.1f ТБ\n", h.ReadTB)
		}
		if h.WrittenGBPerDay > 0 {
			fmt.Printf("  Запись:      ≈ %.0f ГБ/сутки в среднем\n", h.WrittenGBPerDay)
		}
		if h.YearsLeft >= 0 {
			fmt.Printf("  Прогноз:     %s до 10%% ресурса при текущей нагрузке\n", yearsText(h.YearsLeft))
		}
		fmt.Printf("  Наработка:   %d ч (%.1f лет)\n", h.PowerOnH, float64(h.PowerOnH)/8760)
		if h.PowerCycles > 0 {
			fmt.Printf("  Включений:   %d", h.PowerCycles)
			if h.UnsafeShutdowns > 0 {
				fmt.Printf(", отключений с парковкой головок/потерь питания: %d", h.UnsafeShutdowns)
			}
			fmt.Println()
		}
		if h.InterfaceMax != "" {
			fmt.Printf("  Интерфейс:   %s (диск умеет %s)\n", h.InterfaceCurrent, h.InterfaceMax)
		}
		if h.Trim != nil {
			fmt.Printf("  TRIM:        %v\n", map[bool]string{true: "да", false: "нет"}[*h.Trim])
		}
		fmt.Printf("  Температура: %d°C\n", h.TempC)
		for _, f := range h.Findings {
			fmt.Printf("  - [%s] %s\n", f.Status, f.Message)
		}
		if verbose && len(h.Attributes) > 0 {
			// fmt считает ширину в символах (рунах), поэтому кириллица выравнивается.
			// Оценка = VALUE, Худш. = WORST, Порог = THRESH, Показание = RAW.
			fmt.Println("    №  Параметр                               Оценка Худш. Порог  Показание")
			for _, a := range h.Attributes {
				fmt.Printf("  %3d  %-39s %5d %5s %6d  %d  %s\n",
					a.ID, a.NameRu, a.Value, worstText(a.Worst), a.Thresh, a.Raw.Value, rawText(a))
			}
		}
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "ошибка:", err)
	os.Exit(10)
}
