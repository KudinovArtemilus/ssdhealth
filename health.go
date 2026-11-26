package main

import (
	"fmt"
	"strings"
)

// Атрибуты износа SATA SSD у разных производителей. Нормализованное значение
// (VALUE) у них обычно = "% ресурса осталось" (100 → 0). Порядок = приоритет.
var wearAttrs = []struct {
	id   int
	note string
}{
	{231, "SSD_Life_Left"},           // Kingston, SanDisk, многие на Phison/SandForce
	{233, "Media_Wearout_Indicator"}, // Intel
	{177, "Wear_Leveling_Count"},     // Samsung
	{202, "Percent_Lifetime_Remain"}, // Crucial / Micron
	{173, "Wear_Leveling"},           // разные
	{169, "Remaining_Lifetime_Perc"}, // Toshiba/Kioxia, WD
}

// modelWear — модели, у которых износ лежит в "своём" атрибуте, а общий
// список wearAttrs даёт неверный результат. Проверяются раньше общего списка.
// Добавлять сюда только после проверки на реальном диске (флаг -v).
var modelWear = []struct {
	prefix string
	ids    []int
}{
	// Apacer SM210: 177 VALUE всегда 100 (RAW = средний счётчик стираний),
	// остаток ресурса — VALUE атрибутов 239/238. Проверено: 239 = 56,
	// при 1324 стираниях из ~3000 для MLC (≈ 44% использовано).
	{"Apacer SM210", []int{239, 238}},
}

// Если по атрибуту ресурс ≥ 95%, а записано больше suspiciousDriveWrites
// объёмов диска, атрибут, скорее всего, выбран неверно.
const suspiciousDriveWrites = 100

// errorAttr — атрибут, у которого raw > 0 — плохой знак.
// "Состояние" уменьшается на perUnit за каждую единицу raw, но не больше maxPenalty.
type errorAttr struct {
	id         int
	status     Status
	perUnit    int
	maxPenalty int
	hddOnly    bool
	what       string
}

var errorAttrs = []errorAttr{
	{5, StatusWarning, 1, 30, false, "переназначенные сектора/блоки"},
	{187, StatusWarning, 2, 30, false, "неисправимые ошибки (Reported_Uncorrect)"},
	{197, StatusWarning, 2, 40, false, "нестабильные сектора, ждут переназначения"},
	{198, StatusReplace, 5, 50, false, "неисправимые ошибки офлайн-проверки"},
	{199, StatusWarning, 0, 0, false, "CRC-ошибки интерфейса — проверьте SATA-кабель/порт"},
	// Только для HDD — механика:
	{10, StatusWarning, 10, 30, true, "повторные попытки раскрутки (двигатель/питание)"},
	{184, StatusReplace, 30, 30, true, "ошибки сквозной проверки данных (End-to-End)"},
}

const (
	reallocReplace = 100 // столько переназначенных — уже замена

	ssdTempWarnC = 70
	hddTempWarnC = 50 // для HDD долгая работа выше 50°C заметно сокращает жизнь

	// Load_Cycle_Count (парковки головок). Ноутбучные 2.5" HDD обычно
	// рассчитаны на 300–600 тыс. циклов.
	loadCycleWarn    = 300000
	loadCycleReplace = 600000

	lifeWarnPct    = 20
	lifeReplacePct = 5

	projectToPct = 10 // прогноз считаем до этого остатка ресурса
)

// evaluate превращает сырые данные о диске в оценку здоровья.
//
// Две НЕЗАВИСИМЫЕ оценки:
//   - LifeLeftPct ("Ресурс")   — износ флэш-памяти SSD, плановое старение;
//   - HealthPct  ("Состояние") — дефекты: 100 минус штрафы за ошибки,
//     переназначения, сбои. Износ сюда НЕ входит.
//
// Изношенный, но исправный SSD: ресурс 20%, состояние 100%.
// Новый, но с битыми блоками: ресурс 98%, состояние 60%.
// Status — итоговое решение по явным правилам, учитывает обе.
func evaluate(r *driveReport) DiskHealth {
	h := DiskHealth{
		Device:      r.Device.Name,
		Model:       r.ModelName,
		Serial:      r.SerialNumber,
		Firmware:    r.FirmwareVersion,
		CapacityGB:  float64(r.UserCapacity.Bytes) / 1e9,
		TempC:       r.Temperature.Current,
		PowerOnH:    r.PowerOnTime.Hours,
		LifeLeftPct: -1,
		HealthPct:   100,
		Status:      StatusOK,
		YearsLeft:   -1,
		PowerCycles: int64(r.PowerCycleCount),

		InterfaceMax:     r.InterfaceSpeed.Max.String,
		InterfaceCurrent: r.InterfaceSpeed.Current.String,
	}
	if r.Trim != nil {
		t := r.Trim.Supported
		h.Trim = &t
	}
	healthCap := 100 // критичные находки ограничивают оценку сверху

	tempWarn := ssdTempWarnC
	switch {
	case r.NVMeLog != nil:
		h.Kind = "NVMe SSD"
		healthCap = evalNVMe(&h, r.NVMeLog)
	case len(r.ATAAttributes.Table) > 0:
		isHDD := r.RotationRate != nil && *r.RotationRate > 0
		if isHDD {
			h.Kind = "HDD"
			tempWarn = hddTempWarnC
		} else {
			h.Kind = "SATA SSD"
		}
		healthCap = evalATA(&h, r.ATAAttributes.Table, isHDD)
	default:
		h.Kind = "?"
		h.HealthPct = -1
		h.TempWarnC = tempWarn
		h.add(StatusUnknown, "нет SMART-данных (USB-переходник, RAID/RST или драйвер не пропускает запрос)")
		return h
	}

	if r.SmartStatus != nil && !r.SmartStatus.Passed {
		h.add(StatusReplace, "общий SMART-статус: FAILED")
		healthCap = minInt(healthCap, 10)
	}
	if h.TempC >= tempWarn {
		h.add(StatusWarning, fmt.Sprintf("высокая температура: %d°C (норма для %s — до %d°C)", h.TempC, h.Kind, tempWarn-1))
	}
	if h.LifeLeftPct >= 0 {
		switch {
		case h.LifeLeftPct <= lifeReplacePct:
			h.add(StatusReplace, fmt.Sprintf("ресурс почти исчерпан: осталось %d%%", h.LifeLeftPct))
		case h.LifeLeftPct <= lifeWarnPct:
			h.add(StatusWarning, fmt.Sprintf("ресурс заканчивается: осталось %d%%", h.LifeLeftPct))
		}
	}

	h.TempWarnC = tempWarn
	if h.InterfaceMax != "" && h.InterfaceCurrent != "" && h.InterfaceMax != h.InterfaceCurrent {
		h.add(StatusInfo, fmt.Sprintf("интерфейс работает на %s, диск умеет %s — порт/кабель/режим контроллера",
			h.InterfaceCurrent, h.InterfaceMax))
	}
	project(&h)

	h.HealthPct = minInt(clampPct(h.HealthPct), healthCap)
	return h
}

// project — средняя запись в сутки и прогноз срока службы SSD.
// Допущение: нагрузка дальше будет такой же, как в среднем за всё время.
func project(h *DiskHealth) {
	if h.PowerOnH < 24 {
		return
	}
	if h.WrittenTB > 0 {
		h.WrittenGBPerDay = h.WrittenTB * 1000 / (float64(h.PowerOnH) / 24)
	}
	if h.LifeLeftPct < 0 {
		return
	}
	used := 100 - h.LifeLeftPct
	switch {
	case h.LifeLeftPct <= projectToPct:
		h.YearsLeft = 0
	case used <= 0:
		// износ ещё не начался — скорость не оценить
	default:
		perHour := float64(used) / float64(h.PowerOnH)
		years := float64(h.LifeLeftPct-projectToPct) / perHour / 8760
		if years > 99 {
			years = 99
		}
		h.YearsLeft = years
	}
}

// evalNVMe возвращает потолок оценки здоровья.
func evalNVMe(h *DiskHealth, l *nvmeHealthLog) int {
	healthCap := 100
	h.LifeLeftPct = clampPct(100 - l.PercentageUsed)
	h.WrittenTB = float64(l.DataUnitsWritten) * 512000 / 1e12
	h.ReadTB = float64(l.DataUnitsRead) * 512000 / 1e12
	h.PowerCycles = l.PowerCycles
	h.UnsafeShutdowns = l.UnsafeShutdowns
	if h.TempC == 0 {
		h.TempC = l.Temperature
	}
	if h.PowerOnH == 0 {
		h.PowerOnH = l.PowerOnHours
	}

	if l.CriticalWarning != 0 {
		h.add(StatusReplace, fmt.Sprintf("NVMe critical_warning = 0x%02X", l.CriticalWarning))
		healthCap = 10
	}
	if l.AvailableSpareThreshold > 0 && l.AvailableSpare < l.AvailableSpareThreshold {
		h.add(StatusReplace, fmt.Sprintf("резерв блоков %d%% ниже порога %d%%",
			l.AvailableSpare, l.AvailableSpareThreshold))
		healthCap = 10
	}
	if l.MediaErrors > 0 {
		h.add(StatusWarning, fmt.Sprintf("ошибки носителя: %d", l.MediaErrors))
		h.HealthPct -= penalty(l.MediaErrors, 1, 30)
	}
	if l.CriticalTempMinutes > 0 {
		h.add(StatusWarning, fmt.Sprintf("работал выше критической температуры: %d мин", l.CriticalTempMinutes))
	} else if l.WarningTempMinutes > 0 {
		h.add(StatusInfo, fmt.Sprintf("работал выше порога температуры: %d мин", l.WarningTempMinutes))
	}
	return healthCap
}

// evalATA — общая часть для SATA SSD и HDD. Возвращает потолок оценки.
func evalATA(h *DiskHealth, table []ataAttribute, isHDD bool) int {
	healthCap := 100
	byID := make(map[int]ataAttribute, len(table))
	for _, a := range table {
		byID[a.ID] = a
		// Значение упало до порога производителя — диск сам считает себя неисправным.
		if a.Thresh > 0 && a.Value <= a.Thresh {
			h.add(StatusReplace, fmt.Sprintf("атрибут %d %s: %d ≤ порога %d",
				a.ID, a.Name, a.Value, a.Thresh))
			healthCap = 10
		}
	}

	if !isHDD {
		if id, ok := findWearAttr(h.Model, byID); ok {
			h.LifeLeftPct = clampPct(byID[id].Value)
		} else {
			h.add(StatusUnknown, "атрибут износа не найден — модель неизвестна")
		}
		// 241/242 Total_LBAs_Written/Read: у большинства в единицах по 512 байт.
		if a, ok := byID[241]; ok {
			h.WrittenTB = float64(a.Raw.Value) * 512 / 1e12
		}
		if a, ok := byID[242]; ok {
			h.ReadTB = float64(a.Raw.Value) * 512 / 1e12
		}
		// Проверка здравым смыслом: "почти новый" диск, перезаписанный сотни раз.
		if h.LifeLeftPct >= 95 && h.CapacityGB > 0 {
			if dw := h.WrittenTB * 1000 / h.CapacityGB; dw >= suspiciousDriveWrites {
				h.add(StatusUnknown, fmt.Sprintf(
					"ресурс %d%% при %.0f полных перезаписях — атрибут износа, вероятно, неверный (проверьте -v)",
					h.LifeLeftPct, dw))
			}
		}
	}

	for _, e := range errorAttrs {
		if e.hddOnly && !isHDD {
			continue
		}
		a, ok := byID[e.id]
		if !ok || a.Raw.Value <= 0 {
			continue
		}
		st := e.status
		if e.id == 5 && a.Raw.Value >= reallocReplace {
			st = StatusReplace
		}
		h.add(st, fmt.Sprintf("%s: %d", e.what, a.Raw.Value))
		h.HealthPct -= penalty(a.Raw.Value, e.perUnit, e.maxPenalty)
	}

	// Аварийные отключения питания: 174 (Unexpect_Power_Loss у SSD),
	// 192 (Power-Off_Retract у HDD — экстренная парковка головок).
	for _, id := range []int{174, 192} {
		if a, ok := byID[id]; ok {
			h.UnsafeShutdowns = a.Raw.Value & 0xFFFFFFFF
			break
		}
	}

	if isHDD {
		if a, ok := byID[193]; ok {
			switch lc := a.Raw.Value & 0xFFFFFFFF; {
			case lc >= loadCycleReplace:
				h.add(StatusWarning, fmt.Sprintf("парковок головок: %d — механика выработана", lc))
				h.HealthPct -= 25
			case lc >= loadCycleWarn:
				h.add(StatusWarning, fmt.Sprintf("парковок головок: %d — приближается к ресурсу", lc))
				h.HealthPct -= 10
			}
		}
	}
	return healthCap
}

// findWearAttr: сначала правила для конкретной модели, потом общий список.
func findWearAttr(model string, byID map[int]ataAttribute) (int, bool) {
	for _, m := range modelWear {
		if strings.HasPrefix(model, m.prefix) {
			for _, id := range m.ids {
				if _, ok := byID[id]; ok {
					return id, true
				}
			}
		}
	}
	for _, w := range wearAttrs {
		if _, ok := byID[w.id]; ok {
			return w.id, true
		}
	}
	return 0, false
}

// add добавляет находку и повышает общий статус, если она хуже текущего.
func (h *DiskHealth) add(s Status, msg string) {
	h.Findings = append(h.Findings, Finding{Status: s, Message: msg})
	if s.severity() > h.Status.severity() {
		h.Status = s
	}
}

func penalty(raw int64, perUnit, max int) int {
	if perUnit == 0 || raw <= 0 {
		return 0
	}
	if raw >= int64(max/perUnit+1) {
		return max
	}
	return minInt(int(raw)*perUnit, max)
}

func clampPct(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// Свой minInt: встроенный min появился только в Go 1.21.
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
