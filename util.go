package main

// util.go — 共用的小工具。

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// taipei 是台灣時區（沒有日光節約時間，用固定時差就好，不需要時區資料庫）。
var taipei = time.FixedZone("Asia/Taipei", 8*60*60)

func col(fields []string, name string) int {
	for i, f := range fields {
		if strings.TrimSpace(f) == name {
			return i
		}
	}
	return -1
}

func cell(r []any, i int) any {
	if i < 0 || i >= len(r) {
		return nil
	}
	return r[i]
}

func str(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return strings.TrimSpace(fmt.Sprint(t))
	}
}

// num 解析數字，自動去掉千分位逗號與空白；"--"、"----" 之類會回傳 false。
func num(v any) (float64, bool) {
	f, err := strconv.ParseFloat(strings.ReplaceAll(str(v), ",", ""), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func fmtNum(f float64) string {
	return strconv.FormatFloat(math.Round(f*1e4)/1e4, 'f', -1, 64)
}

// parseDate 看得懂 "1151211"、"20261211"、"115/12/11"、"115年12月11日"、"2026-12-11" 這幾種寫法，民國年會自動轉成西元。
func parseDate(s string) (time.Time, error) {
	p := strings.FieldsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
	var y, m, d int
	switch {
	case len(p) == 3:
		y, _ = strconv.Atoi(p[0])
		m, _ = strconv.Atoi(p[1])
		d, _ = strconv.Atoi(p[2])
	case len(p) == 1 && len(p[0]) >= 7:
		n := p[0]
		y, _ = strconv.Atoi(n[:len(n)-4])
		m, _ = strconv.Atoi(n[len(n)-4 : len(n)-2])
		d, _ = strconv.Atoi(n[len(n)-2:])
	default:
		return time.Time{}, fmt.Errorf("日期格式不對：%q", s)
	}
	if y < 1911 {
		y += 1911
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Month() != time.Month(m) || t.Day() != d {
		return time.Time{}, fmt.Errorf("日期不合理：%q", s)
	}
	return t, nil
}

const ymd = "2006-01-02"

func day(t time.Time) string { return t.Format(ymd) }

func mustDay(s string) time.Time {
	t, err := time.Parse(ymd, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// stamp 是現在的台灣時間（RFC3339），寫進資料庫的時間戳記都用這個格式。
// yearsBack 是 t 往前 n 年的同一天；那一年沒有 2/29 時用 2/28。
// 滾動區間（近一年、近 n 年）都從這一天的隔天算起，總表和試算才會一致。
func yearsBack(t time.Time, n int) time.Time {
	s := t.AddDate(-n, 0, 0)
	if s.Month() != t.Month() { // 2/29 往前一年，AddDate 會進位成 3/1
		s = s.AddDate(0, 0, -s.Day())
	}
	return s
}

func stamp() string { return stampAt(time.Now()) }

// stampAt 把 t 轉成跟 stamp 一樣的格式，跟資料庫裡的時間戳記比大小時用。
func stampAt(t time.Time) string { return t.In(taipei).Format(time.RFC3339) }
