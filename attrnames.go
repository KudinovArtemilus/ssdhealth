package main

import (
	"fmt"
	"strings"
)

// Справочник SMART-атрибутов: английское имя (как в smartctl) и русское описание.
//
// Важно: стандарта на номера атрибутов нет. Ниже — общепринятые значения,
// которые совпадают у большинства производителей. Где модель использует номер
// по-своему, это задаётся в modelAttrRu.

type attrInfo struct {
	En string
	Ru string
}

var attrDict = map[int]attrInfo{
	1:   {"Raw_Read_Error_Rate", "Частота ошибок чтения"},
	2:   {"Throughput_Performance", "Производительность"},
	3:   {"Spin_Up_Time", "Время раскрутки шпинделя"},
	4:   {"Start_Stop_Count", "Число пусков/остановок шпинделя"},
	5:   {"Reallocated_Sector_Ct", "Переназначенные сектора"},
	7:   {"Seek_Error_Rate", "Ошибки позиционирования головок"},
	8:   {"Seek_Time_Performance", "Скорость позиционирования"},
	9:   {"Power_On_Hours", "Наработка, часы"},
	10:  {"Spin_Retry_Count", "Повторные попытки раскрутки"},
	11:  {"Calibration_Retry_Count", "Повторные калибровки головок"},
	12:  {"Power_Cycle_Count", "Число включений"},
	13:  {"Read_Soft_Error_Rate", "Исправимые ошибки чтения"},
	169: {"Remaining_Lifetime_Perc", "Остаток ресурса, %"},
	170: {"Available_Reservd_Space", "Доступный резерв блоков"},
	171: {"Program_Fail_Count", "Ошибки записи в ячейки"},
	172: {"Erase_Fail_Count", "Ошибки стирания блоков"},
	173: {"Wear_Leveling", "Выравнивание износа"},
	174: {"Unexpect_Power_Loss_Ct", "Внезапные потери питания"},
	177: {"Wear_Leveling_Count", "Выравнивание износа"},
	179: {"Used_Rsvd_Blk_Cnt_Tot", "Использовано резервных блоков"},
	181: {"Program_Fail_Cnt_Total", "Ошибки записи в ячейки"},
	182: {"Erase_Fail_Count_Total", "Ошибки стирания блоков"},
	183: {"Runtime_Bad_Block", "Понижения скорости / сбойные блоки"},
	184: {"End-to-End_Error", "Ошибки сквозной проверки данных"},
	187: {"Reported_Uncorrect", "Неисправимые ошибки"},
	188: {"Command_Timeout", "Таймауты команд"},
	189: {"High_Fly_Writes", "Запись при высоком полёте головки"},
	190: {"Airflow_Temperature_Cel", "Температура воздуха в корпусе"},
	191: {"G-Sense_Error_Rate", "Удары и вибрация"},
	192: {"Power-Off_Retract_Count", "Отключения питания с парковкой головок"},
	193: {"Load_Cycle_Count", "Циклы парковки головок"},
	194: {"Temperature_Celsius", "Температура"},
	195: {"Hardware_ECC_Recovered", "Ошибки, исправленные ECC"},
	196: {"Reallocated_Event_Count", "События переназначения"},
	197: {"Current_Pending_Sector", "Нестабильные сектора"},
	198: {"Offline_Uncorrectable", "Неисправимые сектора (офлайн)"},
	199: {"UDMA_CRC_Error_Count", "Ошибки передачи по кабелю (CRC)"},
	200: {"Multi_Zone_Error_Rate", "Ошибки записи"},
	202: {"Percent_Lifetime_Remain", "Остаток ресурса, %"},
	220: {"Disk_Shift", "Смещение дисков"},
	222: {"Loaded_Hours", "Часы с загруженными головками"},
	231: {"SSD_Life_Left", "Остаток ресурса SSD"},
	232: {"Available_Reservd_Space", "Доступный резерв блоков"},
	233: {"Media_Wearout_Indicator", "Индикатор износа"},
	240: {"Head_Flying_Hours", "Часы полёта головок"},
	241: {"Total_LBAs_Written", "Всего записано"},
	242: {"Total_LBAs_Read", "Всего прочитано"},
}

// modelAttrRu — модели, у которых номер атрибута значит другое.
// Добавлять после разбора таблицы с реального диска (флаг -v).
var modelAttrRu = []struct {
	prefix string
	names  map[int]string
}{
	{"Apacer SM210", map[int]string{
		// Выведено по данным с завода: RAW 177 ≈ 1324 = средние стирания
		// (155 ТБ записи на 256 ГБ), 239/238 = 56 = остаток ресурса.
		177: "Среднее число стираний (RAW)",
		238: "Остаток ресурса (дубль)",
		239: "Остаток ресурса, %",
	}},
	{"Samsung", map[int]string{
		177: "Остаток ресурса (по стираниям)",
	}},
}

// attrName — английское имя (для таблиц в стиле smartctl).
func attrName(id int) string {
	if a, ok := attrDict[id]; ok {
		return a.En
	}
	return fmt.Sprintf("Attr_%d", id)
}

// attrRu — русское описание с учётом модели диска.
func attrRu(model string, id int) string {
	for _, m := range modelAttrRu {
		if strings.HasPrefix(model, m.prefix) {
			if n, ok := m.names[id]; ok {
				return n
			}
		}
	}
	if a, ok := attrDict[id]; ok {
		return a.Ru
	}
	return "Атрибут производителя"
}

// rawText — RAW в человеческом виде. VALUE/WORST — это условные "баллы"
// производителя, а настоящие числа (часы, градусы, штуки) лежат в RAW.
func rawText(a ataAttribute) string {
	raw := a.Raw.Value
	switch a.ID {
	case 9:
		return fmt.Sprintf("%d ч", raw&0xFFFFFFFF)
	case 3:
		return fmt.Sprintf("%d мс", raw&0xFFFF)
	case 190, 194:
		// Многие диски упаковывают в RAW три байта: текущая, мин, макс:
		// байт 0 = сейчас, байт 2 = минимум, байт 4 = максимум за всё время.
		cur, min, max := raw&0xFF, (raw>>16)&0xFF, (raw>>32)&0xFF
		if min > 0 && max >= cur && min <= cur {
			return fmt.Sprintf("%d °C (мин %d, макс %d)", cur, min, max)
		}
		return fmt.Sprintf("%d °C", cur)
	case 241, 242:
		return fmt.Sprintf("%.1f ТБ", float64(raw)*512/1e12)
	}
	return ""
}

// worstText: 253 в WORST у многих производителей значит "ещё не измерялось".
func worstText(w int) string {
	if w == 253 {
		return "—"
	}
	return fmt.Sprint(w)
}
