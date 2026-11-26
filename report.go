package main

import (
	_ "embed"
	"fmt"
	"html/template"
	"math"
	"os"
)

// Шаблон страницы лежит отдельным файлом и вшивается в exe при сборке.
// На выходе — один самодостаточный .html: без интернета, без JS-библиотек,
// открывается даже в IE11 на Windows 7.
//
//go:embed report.html
var reportHTML string

var reportTmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"ring":      ring,
	"attrBar":   attrBar,
	"tempBar":   tempBar,
	"cls":       statusClass,
	"pctCls":    pctClass,
	"f1":        func(v float64) string { return fmt.Sprintf("%.1f", v) },
	"f0":        func(v float64) string { return fmt.Sprintf("%.0f", v) },
	"years":     yearsText,
	"isKey":     isKeyAttr,
	"countBy":   countByStatus,
	"hoursText": hoursText,
	"deref":     func(b *bool) bool { return b != nil && *b },
	"rawText":   rawText,
	"worstText": worstText,
}).Parse(reportHTML))

func writeHTML(path string, rep Report) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return reportTmpl.Execute(f, rep)
}

// ---------- функции для шаблона ----------

// ringData — кольцевая диаграмма: дуга длиной pct% окружности.
type ringData struct {
	Pct   int
	Dash  string // stroke-dasharray
	Class string
	Empty bool
}

const ringRadius = 48

func ring(pct int) ringData {
	if pct < 0 {
		return ringData{Empty: true, Class: "unk"}
	}
	c := 2 * math.Pi * ringRadius
	return ringData{
		Pct:   pct,
		Dash:  fmt.Sprintf("%.1f %.1f", c*float64(pct)/100, c),
		Class: pctClass(pct),
	}
}

func pctClass(pct int) string {
	switch {
	case pct < 0:
		return "unk"
	case pct > 50:
		return "ok"
	case pct > 20:
		return "warn"
	}
	return "bad"
}

// barData — полоса "значение атрибута" с отметкой порога производителя.
type barData struct {
	ValueW  float64 // ширина полосы, %
	ThreshW float64 // положение отметки порога, %
	Scale   int
	Class   string
}

// attrBar строит полосу только для атрибутов с порогом: без порога
// "запас до порога" не имеет смысла, а VALUE у таких атрибутов (часы,
// температура) — условные баллы, и полоса только вводила бы в заблуждение.
func attrBar(a ataAttribute) barData {
	if a.Thresh == 0 {
		return barData{Class: "none"}
	}
	// Нормализованные значения бывают по шкале 100, 200 или 253.
	// WORST = 253 — "не измерялось", в расчёт шкалы не берём.
	top := a.Value
	if a.Worst != 253 && a.Worst > top {
		top = a.Worst
	}
	scale := 100
	if top > 200 {
		scale = 253
	} else if top > 100 {
		scale = 200
	}
	b := barData{
		ValueW:  100 * float64(a.Value) / float64(scale),
		ThreshW: 100 * float64(a.Thresh) / float64(scale),
		Scale:   scale,
		Class:   "ok",
	}
	margin := float64(a.Value-a.Thresh) / float64(scale-a.Thresh)
	switch {
	case a.Value <= a.Thresh:
		b.Class = "bad"
	case margin < 0.2:
		b.Class = "warn"
	}
	return b
}

type tempData struct {
	W, WarnW float64
	Class    string
}

const tempScaleMax = 80.0

func tempBar(t, warn int) tempData {
	d := tempData{
		W:     math.Min(100, 100*float64(t)/tempScaleMax),
		WarnW: math.Min(100, 100*float64(warn)/tempScaleMax),
		Class: "ok",
	}
	switch {
	case t >= warn:
		d.Class = "bad"
	case t >= warn-5:
		d.Class = "warn"
	}
	return d
}

func statusClass(s Status) string {
	switch s {
	case StatusOK:
		return "ok"
	case StatusWarning:
		return "warn"
	case StatusReplace:
		return "bad"
	case StatusInfo:
		return "info"
	}
	return "unk"
}

func yearsText(y float64) string {
	switch {
	case y < 0:
		return "—"
	case y == 0:
		return "ресурс исчерпан"
	case y >= 99:
		return "> 50 лет"
	case y < 1:
		return fmt.Sprintf("≈ %.0f мес.", y*12)
	}
	return fmt.Sprintf("≈ %.1f лет", y)
}

func hoursText(h int) string {
	return fmt.Sprintf("%d ч (%.1f лет)", h, float64(h)/8760)
}

// isKeyAttr — атрибуты, которые реально участвуют в оценке: выделяем в таблице.
func isKeyAttr(id int) bool {
	for _, e := range errorAttrs {
		if e.id == id {
			return true
		}
	}
	for _, w := range wearAttrs {
		if w.id == id {
			return true
		}
	}
	for _, m := range modelWear {
		for _, x := range m.ids {
			if x == id {
				return true
			}
		}
	}
	return id == 193 || id == 194 || id == 9
}

func countByStatus(disks []DiskHealth, s string) int {
	n := 0
	for _, d := range disks {
		if string(d.Status) == s {
			n++
		}
	}
	return n
}
