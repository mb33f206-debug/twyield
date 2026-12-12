//go:build !js

package main

// csv.go — 把 View 輸出成 Excel 可以直接開的 CSV。

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// excelCode 讓純數字代號在 Excel 裡保持文字，0050 才不會變成 50。
func excelCode(s string) string {
	if s != "" && strings.Trim(s, "0123456789") == "" {
		return `="` + s + `"`
	}
	return s
}

// fixed 把數字格式化成 prec 位小數；nil 輸出空字串。
func fixed(p *float64, prec int) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'f', prec, 64)
}

// csvFiles 是可以輸出的 CSV：網頁下載用的種類、檔名前綴與寫法。命令列和網頁共用。
var csvFiles = []struct {
	kind, prefix string
	write        func(io.Writer, *View) error
}{
	{"main", "tw_yield_", writeMainCSV},
	{"history", "tw_div_history_", writeHistoryCSV},
}

// csvName 是 CSV 的檔名，例如 tw_yield_20261211.csv。
func csvName(prefix string, v *View) string {
	return prefix + strings.ReplaceAll(v.DataDate, "-", "") + ".csv"
}

func newCSV(w io.Writer, header []string) *csv.Writer {
	io.WriteString(w, "\xEF\xBB\xBF") // UTF-8 BOM，讓 Excel 正確顯示中文
	cw := csv.NewWriter(w)
	cw.Write(header)
	return cw
}

// writeMainCSV 輸出總表：當天殖利率與近 3／5／10 年平均。
func writeMainCSV(w io.Writer, v *View) error {
	header := []string{"市場", "類型", "代號", "名稱", "收盤價", "殖利率(%)", "每股股利/近12月配息(元)",
		"股利依據", "配息次數", "本益比", "股價淨值比"}
	for _, n := range v.Wins {
		header = append(header, fmt.Sprintf("近%d年平均配息(元)", n), fmt.Sprintf("近%d年平均殖利率(%%)", n))
	}
	header = append(header, fmt.Sprintf("近%d年有配息年數", v.PaidYears), "下次除息日", "下次配息(元)", "備註", "資料日期")
	cw := newCSV(w, header)
	for _, r := range v.Rows {
		rec := []string{r.Market, r.Kind, excelCode(r.Code), r.Name, fixed(r.Close, 2), fixed(r.Yield, 2), r.Div,
			r.Basis, r.Times, r.PE, r.PB}
		for j := range v.Wins {
			rec = append(rec, fixed(r.AvgCash[j], 3), fixed(r.AvgYield[j], 2))
		}
		paid := ""
		if r.Paid != nil {
			paid = strconv.Itoa(*r.Paid)
		}
		nd, nc := "", ""
		if r.Next != nil {
			nd, nc = r.Next.Date, fmtNum(r.Next.Cash)
		}
		cw.Write(append(rec, paid, nd, nc, r.Note, r.Date))
	}
	cw.Flush()
	return cw.Error()
}

// writeHistoryCSV 輸出歷年配息：每年一欄現金配息、一欄殖利率。
func writeHistoryCSV(w io.Writer, v *View) error {
	label := func(y int) string {
		if y == v.Years[0] {
			return fmt.Sprintf("%d(至%s)", y, v.DataDate[5:])
		}
		return strconv.Itoa(y)
	}
	header := []string{"市場", "類型", "代號", "名稱", "收盤價"}
	for _, y := range v.Years {
		header = append(header, label(y)+"現金配息(元)")
	}
	for _, y := range v.Years {
		header = append(header, label(y)+"殖利率(%)")
	}
	cw := newCSV(w, append(header, "備註"))
	for _, r := range v.Rows {
		rec := []string{r.Market, r.Kind, excelCode(r.Code), r.Name, fixed(r.Close, 2)}
		var mixed []string
		for _, ys := range r.years {
			if ys.Covered {
				rec = append(rec, fixed(&ys.Cash, 3))
			} else {
				rec = append(rec, "")
			}
			if ys.Mixed {
				mixed = append(mixed, strconv.Itoa(ys.Year))
			}
		}
		for _, ys := range r.years {
			if ys.Covered {
				rec = append(rec, fixed(ys.Yield, 2))
			} else {
				rec = append(rec, "")
			}
		}
		note := ""
		if len(mixed) > 0 {
			note = strings.Join(mixed, "、") + " 年同時配股配息，金額含股票股利價值（證交所未分開公布）"
		}
		cw.Write(append(rec, note))
	}
	cw.Flush()
	return cw.Error()
}
