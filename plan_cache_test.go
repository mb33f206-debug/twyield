package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// cacheView 是年配、半年配、季配、月配混在一起的小型資料，有股票也有 ETF（一半有收益平準金），
// 切換任何一項設定，篩選、試算或配置的結果都會跟著變。
func cacheView() *View {
	v := &View{end: mustDay("2026-01-01"), PaidYears: 5}
	for i := range 16 {
		kind := "股票"
		if i%3 == 0 {
			kind = "ETF"
		}
		r := ViewRow{Code: fmt.Sprint(1101 + i), Kind: kind, Close: ptr(20 + float64(i*7%23)), byYear: map[int]*YearStat{}}
		freq := []int{1, 4, 12, 2}[i%4]
		for year := 2021; year <= 2025; year++ {
			for k := range freq {
				date := time.Date(year, time.Month(1+(i+k*12/freq)%12), 15, 0, 0, 0, 0, time.UTC)
				cash := (0.5 + float64((i*5+year)%7)/10) / float64(freq)
				r.divs = append(r.divs, Div{Date: day(date), date: date, Cash: cash, PreClose: *r.Close})
				if kind == "ETF" {
					r.dists = append(r.dists, ETFDist{Date: day(date), Mix: &DistMix{Dividend: 70, Equalization: float64(i % 2 * 30)}})
				}
			}
		}
		slices.SortFunc(r.divs, func(a, b Div) int { return strings.Compare(a.Date, b.Date) })
		slices.SortFunc(r.dists, func(a, b ETFDist) int { return strings.Compare(a.Date, b.Date) })
		for _, d := range r.divs {
			addYearDiv(r.byYear, d)
		}
		v.Rows = append(v.Rows, r)
	}
	return v
}

// 快取（每組設定的篩選與連續解、逐檔試算）不能改變結果：依序切換設定算出來的，要跟每次用新的 View 算的完全相同。
func TestPlanCacheMatchesFresh(t *testing.T) {
	v := cacheView()
	o := PlanOpts{Monthly: 3000, Years: 3, Spread: 3, NHI: nhiDeduct}
	for i, change := range []func(*PlanOpts){
		func(o *PlanOpts) {},
		func(o *PlanOpts) { o.EveryMonth = true },
		func(o *PlanOpts) { o.NHI = nhiAvoid },
		func(o *PlanOpts) { o.Kind = "ETF" },
		func(o *PlanOpts) { o.CountEq = true },
		func(o *PlanOpts) { o.Kind = "" },
		func(o *PlanOpts) { o.Required = map[string]int{"1105": 50} },
		func(o *PlanOpts) { o.Monthly = 5000 },
		func(o *PlanOpts) { o.NHI = nhiDeduct },
		func(o *PlanOpts) { o.Monthly = 200000 }, // 扣保費又有必選股：連續解跟目標有關，不能縮放（見 scaleFree）
		func(o *PlanOpts) { o.Monthly = 5000 },
		func(o *PlanOpts) { o.Years = 1 },
		func(o *PlanOpts) { o.Exclude = map[string]bool{"1101": true} },
		func(o *PlanOpts) { o.Required = nil },
		func(o *PlanOpts) { o.CountEq = false },
		func(o *PlanOpts) { o.Years, o.Spread = 5, 5 },
		func(o *PlanOpts) { o.KeepUneven, o.KeepLoss = true, true },
		func(o *PlanOpts) { o.EveryMonth = false },
		func(o *PlanOpts) { o.Exclude = nil },
		func(o *PlanOpts) { o.Years = 3 },
		func(o *PlanOpts) { o.NHI = nhiAvoid },
	} {
		change(&o)
		want, _ := json.Marshal(buildPlan(cacheView(), o))
		for range 2 { // 第二次完全沿用快取
			if got, _ := json.Marshal(buildPlan(v, o)); string(got) != string(want) {
				t.Fatalf("第 %d 步（%+v）沿用快取的結果跟重算的不同：\n%s\n%s", i, o, got, want)
			}
		}
	}
}

// 改回剛才的月領目標時什麼都不必重解：避開保費時連續解每個分散檔數只留最近一個目標（solutions），
// 要靠 allocation 依分散檔數和月領目標存的結果。
func TestPlanReusesRecentTarget(t *testing.T) {
	for _, nhi := range []string{nhiDeduct, nhiAvoid} {
		v := cacheView()
		o := PlanOpts{Monthly: 3000, EveryMonth: true, Years: 3, Spread: 3, NHI: nhi}
		first := buildPlan(v, o)
		if first.Warn != "" || len(first.Holdings) == 0 {
			t.Fatalf("%s：每月 3,000 元應該湊得出來：%s", nhi, first.Warn)
		}
		want, _ := json.Marshal(first)
		other := o
		other.Monthly = 5000
		buildPlan(v, other)
		cache := v.planFor(o)
		solved := maps.Clone(cache.solutions)
		if got, _ := json.Marshal(buildPlan(v, o)); string(got) != string(want) {
			t.Fatalf("%s：改回每月 3,000 元的結果跟第一次的不同：\n%s\n%s", nhi, got, want)
		}
		for k, c := range cache.solutions {
			if old, ok := solved[k]; !ok || c.monthly != old.monthly {
				t.Fatalf("%s：改回每月 3,000 元時又解了一次分散 %d 檔", nhi, k)
			}
		}
	}
}

// 依目標存的快取滿了時只拿掉其他月領目標的：這次請求剛存的分散檔數不會被自己後面的比較表擠掉。
func TestTargetCacheKeepsCurrentTarget(t *testing.T) {
	m := map[targetKey]int{}
	for k := 1; k < targetSlots; k++ {
		remember(m, targetKey{k, 3000}, k)
	}
	remember(m, targetKey{1, 5000}, 1) // 剛好滿
	remember(m, targetKey{3, 5000}, 3) // 滿了：拿掉 3,000 元的
	if len(m) != 2 || m[targetKey{1, 5000}] != 1 || m[targetKey{3, 5000}] != 3 {
		t.Fatalf("應該只留每月 5,000 元的兩組：%v", m)
	}
}
