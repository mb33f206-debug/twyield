//go:build !js

package main

// calc.go — 把資料庫裡的快照、計算結果表與預告表合起來，算出網頁與 CSV 要顯示的數字。
//
//	ETF 殖利率         近 12 個月現金配息合計 ÷ 最新收盤價 × 100%
//	近 N 年平均配息    近 N 年（到資料日期為止）現金配息合計 ÷ N，金額是當時實際每股配發的金額
//	近 N 年平均殖利率  近 N 年每次「現金配息 ÷ 除息前收盤價」加總 ÷ N；
//	                   用配息當時的股價，所以不受股票分割（例如 0050 一拆四）影響
//
// 配息事件有兩個來源：
//
//	計算結果表（result）  除息後公布，有官方的除息前收盤價；但上市「權息」只有「權值+息值」
//	預告表（announce）    除息前公布，現金股利與配股分開；每天記下來，可以補上「權息」的現金，
//	                      也能補上計算結果表還沒抓到的最近幾筆
//
// 兩者都有時，現金用預告表、除息前收盤價用計算結果表；缺除息前收盤價時，用資料庫裡除息日前最後一個收盤價。
// 過去的上市「權息」沒有預告表可以拆，靠背景慢慢抓的除權息明細（div_detail）補上現金。
// 只有除權（配股或現金增資）的也留著，現金是 0：殖利率、配息次數都不算它，只有算含息報酬時讓股數變多。

import (
	"slices"
	"sort"
	"strconv"
	"time"
)

// buildView 從資料庫算出最新的 View。資料庫是空的時候回傳 nil。
func buildView(st *Store, years int) (*View, error) {
	rows, dates, err := st.LatestSnapshot()
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	results, err := st.Results()
	if err != nil {
		return nil, err
	}
	anns, err := st.Announces()
	if err != nil {
		return nil, err
	}
	cov, err := st.Coverage()
	if err != nil {
		return nil, err
	}
	details, err := st.Details()
	if err != nil {
		return nil, err
	}
	dists, err := st.Dists()
	if err != nil {
		return nil, err
	}

	dataDate := ""
	for _, d := range dates {
		if d > dataDate {
			dataDate = d
		}
	}
	end := mustDay(dataDate)
	v := &View{DataDate: dataDate, Built: time.Now().UnixNano(), Dates: dates, PaidYears: years, Wins: []int{},
		byCode: map[string]int{}, cov: cov, end: end, dataYear: map[string]int{}}
	for _, n := range []int{3, 5, 10} {
		if n <= years {
			v.Wins = append(v.Wins, n)
		}
	}
	for y := end.Year(); y > end.Year()-years; y-- {
		v.Years = append(v.Years, y)
	}

	// 每個市場的近一年和近 N 年都以該市場自己的收盤日為準。
	type window struct {
		end, l12From time.Time
		winFrom      []time.Time
	}
	windows := make(map[string]window, len(dates))
	for market, date := range dates {
		last := mustDay(date)
		v.dataYear[market] = last.Year()
		w := window{end: last, l12From: yearsBack(last, 1).AddDate(0, 0, 1)}
		for _, n := range v.Wins {
			w.winFrom = append(w.winFrom, yearsBack(last, n).AddDate(0, 0, 1))
		}
		windows[market] = w
	}

	for _, m := range markets {
		ci := CoverageInfo{Market: m.label}
		for y := end.Year() - years; y <= end.Year(); y++ {
			if v.covered(m.label, y) {
				ci.Have = append(ci.Have, y)
			} else {
				ci.Missing = append(ci.Missing, y)
			}
		}
		v.Coverage = append(v.Coverage, ci)
	}

	divs := mergeDivs(st, results, anns, details, dates, cov)
	upcoming := map[string]Announce{}
	for _, a := range anns {
		d := day(a.Date)
		// 另一個市場的收盤資料比較新時，這一天的結果表可能已經抓到了，不能再當作「下一次」重複算
		if d > dates[a.Market] && !slices.ContainsFunc(divs[a.Code], func(x Div) bool { return x.Date == d }) {
			if u, ok := upcoming[a.Code]; !ok || a.Date.Before(u.Date) {
				upcoming[a.Code] = a
			}
		}
	}

	// 剛轉上市（櫃）的證券：另一個市場的快照還沒更新時，同一個代號會出現兩次，只留收盤日比較新的那一筆。
	at := make(map[string]int, len(rows))
	unique := make([]Row, 0, len(rows))
	for _, r := range rows {
		if i, ok := at[r.Code]; ok {
			if dates[r.Market] > dates[unique[i].Market] {
				unique[i] = r
			}
			continue
		}
		at[r.Code] = len(unique)
		unique = append(unique, r)
	}

	for _, r := range unique {
		w := windows[r.Market]
		vr := ViewRow{Market: r.Market, Kind: r.Kind, Code: r.Code, Name: r.Name, Date: dates[r.Market],
			PE: r.PE, PB: r.PB,
			AvgCash: make([]*float64, len(v.Wins)), AvgYield: make([]*float64, len(v.Wins)), divs: divs[r.Code]}
		vr.mkts = []string{r.Market}
		for _, d := range vr.divs {
			if !slices.Contains(vr.mkts, d.Market) {
				vr.mkts = append(vr.mkts, d.Market)
			}
		}
		if r.Kind == "ETF" {
			vr.dists = dists[r.Code]
		} else {
			vr.Div, vr.Basis, vr.Times = r.Div, r.Basis, r.Times
			if r.HasYield {
				vr.Yield = ptr(r.Yield)
			}
		}
		if r.HasClose {
			vr.Close = ptr(r.Close)
		}

		coversYears := func(from, to int) bool { return v.coversYears(&vr, from, to) }

		// 查不到除息前股價的配息，殖利率不能當 0 算，對應的殖利率欄位留空。
		sumCash := make([]float64, len(v.Wins))
		sumYield := make([]float64, len(v.Wins))
		noPrice := make([]bool, len(v.Wins))
		byYear := map[int]*YearStat{}
		l12Cash, l12Yield, l12N, l12Split, l12NoPrice := 0.0, 0.0, 0, false, false
		for _, d := range vr.divs {
			if d.date.After(w.end) || d.Cash <= 0 { // 只有除權的不算配息
				continue
			}
			y, hasY := addYearDiv(byYear, d)
			for j := range v.Wins {
				if !d.date.Before(w.winFrom[j]) {
					sumCash[j] += d.Cash
					sumYield[j] += y
					noPrice[j] = noPrice[j] || !hasY
				}
			}
			if !d.date.Before(w.l12From) {
				l12Cash += d.Cash
				l12Yield += y
				l12N++
				l12NoPrice = l12NoPrice || !hasY
				if hasY && r.HasClose && likelySplit(d.PreClose, r.Close) {
					l12Split = true
				}
			}
		}
		vr.byYear = byYear
		for _, y := range v.Years {
			ys := YearStat{Year: y}
			if b := byYear[y]; b != nil {
				ys = *b
			}
			if !ys.noPrice {
				ys.Yield = ptr(ys.yield)
			}
			ys.Covered = coversYears(y, y)
			vr.years = append(vr.years, ys)
		}
		for j, n := range v.Wins {
			if v.coversWindow(&vr, w.winFrom[j], w.end) {
				vr.AvgCash[j] = ptr(sumCash[j] / float64(n))
				if !noPrice[j] {
					vr.AvgYield[j] = ptr(sumYield[j] / float64(n) * 100)
				}
			}
		}
		if coversYears(end.Year()-years+1, end.Year()) {
			c := 0
			for _, ys := range vr.years {
				if ys.Cash > 0 {
					c++
				}
			}
			vr.Paid = &c
		}

		if r.Kind == "ETF" {
			if !v.coversWindow(&vr, w.l12From, w.end) {
				vr.Basis = "配息資料還沒抓齊"
			} else {
				vr.Basis = "近 12 個月配息"
				vr.Div = fmtNum(l12Cash)
				vr.Times = strconv.Itoa(l12N)
				switch {
				case l12Split && l12NoPrice:
					vr.Note = "近一年疑似股票分割，且有配息查不到除息前股價，無法計算殖利率"
				case l12Split:
					vr.Yield = ptr(l12Yield * 100)
					vr.Note = "近一年疑似股票分割，殖利率改用每次配息÷除息前股價加總"
				case r.HasClose && r.Close > 0:
					vr.Yield = ptr(l12Cash / r.Close * 100)
				}
			}
		}
		if a, ok := upcoming[r.Code]; ok {
			n := &Next{Date: day(a.Date), Cash: a.Cash, Stock: a.stock()}
			if r.HasClose && r.Close > 0 {
				n.EstYield = ptr(a.Cash / r.Close * 100)
			}
			vr.Next = n
		}
		v.byCode[r.Code] = len(v.Rows)
		v.Rows = append(v.Rows, vr)
	}
	return v, nil
}

// mergeDivs 合併計算結果表、權息明細與預告表，回傳每檔證券由舊到新的配息。
// 預告表只取已經到除息日（不晚於該市場資料日期）的。計算結果表已經抓到那一天、卻沒有這一筆的不算：
// 那是改期或取消的預告（程式沒開的期間從預告表消失，就會一直留在資料庫裡）。
func mergeDivs(st *Store, results []Event, anns []Announce, details map[string]map[string]Detail,
	dates map[string]string, cov map[string]map[int]time.Time) map[string][]Div {
	type key struct{ code, date string }
	m := map[key]*Div{}
	for _, e := range results {
		d := day(e.Date)
		x := &Div{Date: d, date: e.Date, Cash: e.Cash, PreClose: e.PreClose,
			Market: e.Market, Mixed: e.Mixed, Stock: e.Stock, Source: "結果表"}
		if dt, ok := details[e.Code][d]; ok && e.Mixed {
			// 明細的現金可能是 0（其實只有配股），一樣留著算含息報酬
			x.Cash, x.Stock, x.Mixed, x.Source = max(dt.Cash, 0), dt.Stock, false, "結果表＋明細"
		}
		m[key{e.Code, d}] = x
	}
	for _, a := range anns {
		d := day(a.Date)
		if d > dates[a.Market] {
			continue
		}
		stock := a.stock()
		if x, ok := m[key{a.Code, d}]; ok {
			// 預告表只有無償配股；結果表已經有股數（例如上櫃的現金增資換算）而預告表沒寫時，留著結果表的
			if stock > 0 || x.Mixed {
				x.Stock = stock
			}
			x.Cash, x.Mixed, x.Source = a.Cash, false, "兩者"
		} else if through, ok := cov[a.Market][a.Date.Year()]; !ok || through.Before(a.Date) {
			m[key{a.Code, d}] = &Div{Date: d, date: a.Date, Cash: a.Cash, Stock: stock, Market: a.Market, Source: "預告表"}
		}
	}
	out := map[string][]Div{}
	for k, d := range m {
		if d.PreClose <= 0 {
			if c, ok := st.CloseBefore(k.code, d.Date); ok {
				d.PreClose = c
			}
		}
		out[k.code] = append(out[k.code], *d)
	}
	for _, list := range out {
		sort.Slice(list, func(i, j int) bool { return list[i].Date < list[j].Date })
	}
	return out
}

func ptr(f float64) *float64 { return &f }
