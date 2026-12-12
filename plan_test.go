package main

import (
	"math"
	"math/rand"
	"net/url"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6*math.Max(1, math.Abs(b)) }

func TestSimplex(t *testing.T) {
	// 最大化 x+y，x ≤ 1、y ≤ 2、x+y ≤ 2.5：最佳值 2.5，只有第三條限制有影子價格 1
	z, dual := simplex([][]float64{{1, 0}, {0, 1}, {1, 1}}, []float64{1, 2, 2.5}, []float64{1, 1})
	if !near(z[0]+z[1], 2.5) || !near(dual[0], 0) || !near(dual[1], 0) || !near(dual[2], 1) {
		t.Fatalf("z=%v dual=%v", z, dual)
	}
	// 無界
	if z, _ := simplex([][]float64{{-1}}, []float64{1}, []float64{1}); z != nil {
		t.Fatalf("應該無界，got %v", z)
	}
}

func cand(est float64) Candidate { return Candidate{Est: est, lp: est} }

func TestPlanDefaultYearsRequiresCoverage(t *testing.T) {
	if _, err := planOpts(url.Values{"monthly": {"1"}}, 3); err == nil {
		t.Fatal("資料只有三年，不能用預設五年試算")
	}
}

func TestPlanRoundedCapital(t *testing.T) {
	v := &View{end: mustDay("2026-01-01")}
	for i, code := range []string{"A", "B"} {
		price := float64(10 + i)
		r := ViewRow{Code: code, Close: ptr(price), byYear: map[int]*YearStat{}}
		for year := 2023; year <= 2025; year++ {
			date := time.Date(year, 6, 1, 0, 0, 0, 0, time.UTC)
			r.byYear[year] = &YearStat{Cash: price * 0.06, yield: 6}
			r.divs = append(r.divs, Div{Date: day(date), date: date, Cash: price * 0.06, PreClose: price})
		}
		v.Rows = append(v.Rows, r)
	}
	o := PlanOpts{Monthly: 1, Years: 3, Spread: 2, NHI: nhiAvoid}
	p := buildPlan(v, o)
	// 原來各配置 100 元，股價 11 元的 B 進位後需要 110 元，A 也要補到 110 元。
	if !near(p.Capital, 220) || len(p.Compare) != 2 || p.Compare[1].Capital != p.Capital {
		t.Fatalf("進位後的本金與比較表不符：%v，%v", p.Capital, p.Compare)
	}
	if p.Warn != "" || len(p.Holdings) != 2 || !near(p.Holdings[0].Weight, 50) || p.Net < 12 {
		t.Fatalf("未達入帳或分散目標：%+v", p)
	}
	o.Spread = 1
	if one := buildPlan(v, o); one.Capital != p.Compare[0].Capital {
		t.Fatalf("切換分散檔數後本金不符：%v，%v", one.Capital, p.Compare)
	}
	o.Monthly = 5
	if larger := buildPlan(v, o); larger.Net < 60 || larger.Capital <= p.Capital {
		t.Fatal("提高月領目標後應重算股數")
	}
	o.Spread = 2
	o.Exclude = map[string]bool{"A": true}
	if fewer := buildPlan(v, o); len(fewer.Holdings) != 0 || fewer.Warn == "" || len(fewer.Excluded) != 1 {
		t.Fatal("排除股票後應重新篩選，並保留指定的最低分散檔數")
	}
}

func TestBalanceShares(t *testing.T) {
	for _, tc := range []struct {
		name   string
		orders []shareOrder
		want   int64
	}{
		{"提高共同金額", []shareOrder{{10, 10, 100}, {12, 9, 100}}, 240},
		{"超過股數上限", []shareOrder{{10, 10, 11}, {12, 9, 10}}, 0},
		{"補買第三檔", []shareOrder{{10, 10, 10}, {12, 9, 9}, {4, 0, 2}}, 216},
		{"容量不足", []shareOrder{{10, 10, 10}, {12, 9, 9}, {4, 0, 1}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ok := balanceShares(tc.orders, 2); ok != (tc.want > 0) {
				t.Fatalf("可行性錯誤：%v", tc.orders)
			}
			if tc.want == 0 {
				return
			}
			var total int64
			for _, o := range tc.orders {
				if o.count > o.limit || 2*o.price*o.count > tc.want {
					t.Fatalf("超過上限：%v", o)
				}
				total += o.price * o.count
			}
			if total != tc.want {
				t.Fatalf("總額 = %d，預期 %d", total, tc.want)
			}
		})
	}
}

func TestMonthlyAllocationMatchesFullPool(t *testing.T) {
	rng := rand.New(rand.NewSource(592))
	for trial := range 80 {
		pool := make([]Candidate, 36+rng.Intn(32))
		k := 1 + rng.Intn(15)
		var caps []float64
		if trial%2 == 0 {
			caps = make([]float64, len(pool))
		}
		for i := range pool {
			c := cand(1 + rng.Float64()*9)
			freq := []int{1, 4, 12}[rng.Intn(3)]
			start := rng.Intn(12)
			for j := range freq {
				c.Share[(start+j*12/freq)%12] = 1 / float64(freq)
			}
			pool[i] = c
			if caps != nil {
				caps[i] = rng.Float64() * 60
			}
		}
		y := allocate(pool, true, k, caps)
		want := allocateLP(pool, true, k, caps)
		if (y == nil) != (want == nil) || !near(sum(y), sum(want)) {
			t.Fatalf("第 %d 組，子問題本金 %v，完整問題本金 %v", trial, sum(y), sum(want))
		}
		if y == nil {
			continue
		}
		var months [12]float64
		for i, amount := range y {
			if amount > sum(y)/float64(k)+1e-6 || caps != nil && amount > caps[i]+1e-6 {
				t.Fatalf("第 %d 組超過持股上限", trial)
			}
			for m, part := range pool[i].Share {
				months[m] += amount * pool[i].lp / 100 * part
			}
		}
		for m, amount := range months {
			if amount < 1-1e-6 {
				t.Fatalf("第 %d 組，%d 月未達標", trial, m+1)
			}
		}
	}
}

func TestEqualizationUsesEachPreClose(t *testing.T) {
	v := &View{end: mustDay("2026-01-01")}
	r := ViewRow{Kind: "ETF", Close: ptr(40), byYear: map[int]*YearStat{}}
	for year := 2023; year <= 2025; year++ {
		r.byYear[year] = &YearStat{Cash: 4, yield: 15}
		for _, m := range []time.Month{time.March, time.September} {
			date := time.Date(year, m, 1, 0, 0, 0, 0, time.UTC)
			pre, eq := 40.0, 0.0
			if m == time.March {
				pre, eq = 20, 100
			}
			r.divs = append(r.divs, Div{Date: day(date), date: date, Cash: 2, PreClose: pre})
			r.dists = append(r.dists, ETFDist{Date: day(date), Mix: &DistMix{Equalization: eq}})
		}
	}
	// 三月的 2/20 全是平準金，扣除後只剩九月的 2/40。
	for include, want := range map[bool]float64{true: 15, false: 5} {
		c, why := evalCandidate(v, &r, PlanOpts{Years: 3, CountEq: include})
		if why != "" || !near(c.MedYield, want) {
			t.Fatalf("計入平準金 %v，殖利率 = %v，預期 %v，%s", include, c.MedYield, want, why)
		}
	}
}

func TestAllocateAverage(t *testing.T) {
	// 每檔最多一半：選殖利率最高的兩檔各一半。每月領 1 元要 1 ÷ ((10%+8%)/2/12) = 133.33 元
	cands := []Candidate{cand(10), cand(8), cand(6)}
	y := allocate(cands, false, 2, nil)
	if !near(y[0], 200.0/3) || !near(y[1], 200.0/3) || !near(y[2], 0) {
		t.Fatalf("y=%v", y)
	}
	// 不限制：全部放最高的，1 ÷ (10%/12) = 120
	y = allocate(cands, false, 1, nil)
	if !near(y[0], 120) || !near(sum(y), 120) {
		t.Fatalf("y=%v", y)
	}
	// 分散檔數比標的還多：做不到
	if y := allocate(cands, false, 4, nil); y != nil {
		t.Fatalf("y=%v", y)
	}
}

func TestAllocateEveryMonth(t *testing.T) {
	// A 只在 1–6 月入帳、殖利率 12%；B 只在 7–12 月、6%。每個月都要 1 元：A 50 元、B 100 元。
	a, b := cand(12), cand(6)
	for m := 0; m < 6; m++ {
		a.Share[m], b.Share[m+6] = 1.0/6, 1.0/6
	}
	y := allocate([]Candidate{a, b}, true, 1, nil)
	if !near(y[0], 50) || !near(y[1], 100) {
		t.Fatalf("y=%v", y)
	}
	// 只有 A：7–12 月沒有入帳，做不到
	if y := allocate([]Candidate{a}, true, 1, nil); y != nil {
		t.Fatalf("y=%v", y)
	}
}

func TestAllocateCapIsRelative(t *testing.T) {
	// 每一檔最多占實際投入總額的一半。
	a, b, c := cand(10), cand(10), cand(10)
	for m := 0; m < 12; m++ {
		a.Share[m], b.Share[m] = 1.0/12, 1.0/12
	}
	c.Share[0] = 1
	y := allocate([]Candidate{a, b, c}, true, 2, nil)
	if y == nil {
		t.Fatal("應該湊得出來")
	}
	for j := range y {
		if y[j] > sum(y)/2+1e-9 {
			t.Fatalf("y=%v 超過一半", y)
		}
	}
}

func TestAllocateAbsoluteCaps(t *testing.T) {
	// 兩檔都是 12%（每 100 元每月 1 元）：A 最多 30，其餘放 B。
	y := allocate([]Candidate{cand(12), cand(12)}, false, 1, []float64{30, math.Inf(1)})
	if !near(y[0], 30) || !near(y[1], 70) {
		t.Fatalf("y=%v", y)
	}
	// 殖利率高的有上限時，先用滿再用低的：A 18% 最多 30（每月 0.45），剩下 0.55 用 B 6% 要 110。
	y = allocate([]Candidate{cand(18), cand(6)}, false, 1, []float64{30, math.Inf(1)})
	if !near(y[0], 30) || !near(y[1], 110) {
		t.Fatalf("y=%v", y)
	}
	// 兩檔都只能放 30：每月最多 0.6，做不到
	if y := allocate([]Candidate{cand(12), cand(12)}, false, 1, []float64{30, 30}); y != nil {
		t.Fatalf("y=%v", y)
	}
}

func TestAvoidPremiumUsesFullShareCap(t *testing.T) {
	c := cand(12)
	c.Price = 100
	c.pays = []payment{{subj: nhiThreshold / 2}}
	o := PlanOpts{Monthly: 1, NHI: nhiAvoid}
	pool := []Candidate{c}
	y := allocate(pool, false, 1, capsFor(pool, o))
	if len(y) != 1 || !near(y[0], 100) {
		t.Fatalf("一股就能達標，投入金額 = %v", y)
	}
}

// maxIncome 是舊的寫法：最大化每 1 元本金的每月收入 t（Σx ≤ 1）。本金最少的解應該跟它一樣：Σx ÷ t。
func maxIncome(cands []Candidate, everyMonth bool, spread int) float64 {
	n, months := len(cands), 1
	if everyMonth {
		months = 12
	}
	var A [][]float64
	var b []float64
	for m := 0; m < months; m++ {
		row := make([]float64, n+1)
		for j, c := range cands {
			if everyMonth {
				row[j] = -c.lp / 100 * c.Share[m]
			} else {
				row[j] = -c.lp / 100 / 12
			}
		}
		row[n] = 1
		A, b = append(A, row), append(b, 0)
	}
	all := make([]float64, n+1)
	for j := 0; j < n; j++ {
		all[j] = 1
	}
	A, b = append(A, all), append(b, 1)
	if spread > 1 {
		for j := 0; j < n; j++ {
			row := make([]float64, n+1)
			for k := 0; k < n; k++ {
				row[k] = -1 / float64(spread)
			}
			row[j] += 1
			A, b = append(A, row), append(b, 0)
		}
	}
	obj := make([]float64, n+1)
	obj[n] = 1
	z, _ := simplex(A, b, obj)
	if z == nil || z[n] <= 1e-12 {
		return math.Inf(1)
	}
	return sum(z[:n]) / z[n]
}

func TestAllocateMatchesMaxIncome(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for trial := 0; trial < 200; trial++ {
		n := 2 + rng.Intn(12)
		every := trial%2 == 0
		spread := 1 + rng.Intn(n)
		cands := make([]Candidate, n)
		for j := range cands {
			cands[j] = cand(1 + rng.Float64()*9)
			if rng.Intn(3) == 0 {
				for m := range cands[j].Share {
					cands[j].Share[m] = 1.0 / 12
				}
			} else {
				f := []int{1, 2, 4}[rng.Intn(3)]
				start := rng.Intn(12)
				for k := 0; k < f; k++ {
					cands[j].Share[(start+k*12/f)%12] += 1 / float64(f)
				}
			}
		}
		want := maxIncome(cands, every, spread)
		y := allocate(cands, every, spread, nil)
		if math.IsInf(want, 1) {
			if y != nil {
				t.Fatalf("trial %d：應該做不到，got %v", trial, y)
			}
			continue
		}
		if y == nil || !near(sum(y), want) {
			t.Fatalf("trial %d：本金 %v，舊寫法 %v", trial, y, want)
		}
		// 每個月（或平均）都要達標、分散限制要守住
		for m := 0; m < 12; m++ {
			got := 0.0
			for j, c := range cands {
				if every {
					got += y[j] * c.lp / 100 * c.Share[m]
				} else {
					got += y[j] * c.lp / 100 / 12
				}
			}
			if got < 1-1e-6 {
				t.Fatalf("trial %d：%d 月只有 %v", trial, m+1, got)
			}
		}
		for j := range y {
			if y[j] > sum(y)/float64(spread)+1e-6 {
				t.Fatalf("trial %d：第 %d 檔超過 1/%d", trial, j, spread)
			}
		}
	}
}

func TestHoldingPremium(t *testing.T) {
	// 年配一次每股 5 元、要全部算補充保費。保守估計（4%）比最近一年（5%）低，但保費用實際配息算。
	c := Candidate{Price: 100, Est: 4, CurYield: 5, pays: []payment{{cash: 5, subj: 5, raw: 5}}}
	// 3000 股：單次 15000，不到 2 萬不扣
	if h := holding(c, 3000); h.Premium != 0 || !near(h.MaxPay, 15000) || !near(h.Annual, 12000) {
		t.Fatalf("%+v", h)
	}
	// 4000 股：單次剛好 2 萬，要扣 2.11%
	if h := holding(c, 4000); !near(h.Premium, 20000*nhiRate) {
		t.Fatalf("%+v", h)
	}
	// 每一筆都要不到 2 萬：最多 3999 股
	if n := c.maxShares(); n != 3999 {
		t.Fatalf("maxShares=%d", n)
	}
	// 疑似分割換算後每股只算 2 元，但壓 2 萬時用沒換算的 5 元
	c.pays = []payment{{cash: 2, subj: 2, raw: 5}}
	if n := c.maxShares(); n != 3999 {
		t.Fatalf("maxShares=%d", n)
	}
	// 不用算補充保費的（例如只配海外所得）：不限
	if n := (Candidate{pays: []payment{{cash: 5}}}).maxShares(); n != -1 {
		t.Fatalf("maxShares=%d", n)
	}
}

func TestTableEventsStock(t *testing.T) {
	tb := Table{
		Fields: []string{"資料日期", "股票代號", "除權息前收盤價", "除權息參考價", "權值+息值", "權/息"},
		Data: [][]any{
			{"114年01月06日", "6658", "76.80", "75.66", "1.135552", "權"},
			{"114年06月04日", "1605", "20.90", "20.36", "0.536107", "權息"},
			{"114年07月01日", "2330", "1000", "995", "5", "息"},
		},
	}
	ev, err := tableEvents(tb, "上市", twseCols)
	if err != nil || len(ev) != 3 {
		t.Fatalf("%v %v", ev, err)
	}
	if ev[0].Cash != 0 || !near(ev[0].Stock, 76.80/75.66-1) {
		t.Fatalf("權：%+v", ev[0])
	}
	if !ev[1].Mixed || ev[1].Cash != 0.536107 || ev[1].Stock != 0 {
		t.Fatalf("權息：%+v", ev[1])
	}
	if ev[2].Cash != 5 || ev[2].Stock != 0 {
		t.Fatalf("息：%+v", ev[2])
	}
}

func TestTotalReturnCountsStockOnly(t *testing.T) {
	// 第一年配 1 元，第二年只配股 10%（股價從 22 掉到 20），現在 20 元：含息報酬 = (20×1.1 + 1)/21 − 1
	d := func(s string, cash, pre, stock float64) Div {
		return Div{Date: s, date: mustDay(s), Cash: cash, PreClose: pre, Stock: stock}
	}
	divs := []Div{d("2024-07-01", 1, 21, 0), d("2025-07-01", 0, 22, 0.1)}
	tr := totalReturn(divs, 2024, mustDay("2026-12-11"), 20)
	if tr == nil || !near(*tr, ((20*1.1+1)/21-1)*100) {
		t.Fatalf("got %v", tr)
	}
}

func TestOverseasRule(t *testing.T) {
	cases := map[string]bool{
		"受益權單位投資於中華民國境外所得之利息收入、收益平準金":      true,
		"本基金非投資中華民國及中國大陸地區(不含港澳地區)所得之現金股利": true,
		"本基金投資中華民國及大陸地區以外地區所得之下列各款收益":      true,
		"本基金投資中華民國境內外所得之利息收入":              false,
		"投資於中華民國境內所得之現金股利":                 false,
		"本基金投資所得之現金股利、稅後利息收入":              false,
	}
	for s, want := range cases {
		if got := isOverseas(s); got != want {
			t.Errorf("%s：got %v", s, got)
		}
	}
}

func TestMedian(t *testing.T) {
	if median([]float64{3, 1, 2}) != 2 || median([]float64{4, 1, 3, 2}) != 2.5 || median([]float64{7}) != 7 {
		t.Fatal("median")
	}
}

func TestPayFreq(t *testing.T) {
	d := func(s string) time.Time { return mustDay(s) }
	cases := []struct {
		dates []time.Time
		want  int
	}{
		{nil, 1},
		{[]time.Time{d("2025-07-01")}, 1},
		{[]time.Time{d("2024-07-10"), d("2025-06-28"), d("2026-07-15")}, 1},
		{[]time.Time{d("2025-01-17"), d("2025-04-23"), d("2025-07-21"), d("2025-10-23"), d("2026-01-22")}, 4},
		{[]time.Time{d("2026-01-15"), d("2026-02-12"), d("2026-03-17"), d("2026-04-16"), d("2026-05-18")}, 12},
		{[]time.Time{d("2025-03-10"), d("2025-09-10"), d("2026-03-11")}, 2},
	}
	for _, c := range cases {
		if got := payFreq(c.dates); got != c.want {
			t.Errorf("%v: got %d want %d", c.dates, got, c.want)
		}
	}
}

func TestMixSubject(t *testing.T) {
	// 0056 有一次只公告股利 57%：沒說明的 43% 保守當作要算
	if s := (DistMix{Dividend: 57}).Subject(); !near(s, 100) {
		t.Fatalf("got %v", s)
	}
	if s := (DistMix{Dividend: 18, Capital: 82}).Subject(); !near(s, 18) {
		t.Fatalf("got %v", s)
	}
	if s := (DistMix{Interest: 30, Equalization: 70}).Subject(); !near(s, 30) {
		t.Fatalf("got %v", s)
	}
}

func TestTotalReturnBigStockDividend(t *testing.T) {
	// 每股配 1 股（股數變兩倍），股價從 40 變 21：不是分割，要算得出來
	d := func(s string, cash, pre, stock float64) Div {
		return Div{Date: s, date: mustDay(s), Cash: cash, PreClose: pre, Stock: stock}
	}
	divs := []Div{d("2024-07-01", 0, 40, 1), d("2025-07-01", 1, 21, 0)}
	tr := totalReturn(divs, 2024, mustDay("2026-12-11"), 20)
	if tr == nil || !near(*tr, ((20*2+2)/40.0-1)*100) {
		t.Fatalf("got %v", tr)
	}
	// 真的分割（股價變四分之一、沒有配股）：算不出來
	divs = []Div{d("2024-07-01", 1, 200, 0), d("2025-07-01", 0.3, 50, 0)}
	if tr := totalReturn(divs, 2024, mustDay("2026-12-11"), 50); tr != nil {
		t.Fatalf("got %v", *tr)
	}
}

func TestAnnounceStock(t *testing.T) {
	if s := (Announce{StockRatio: 50}).stock(); !near(s, 0.05) {
		t.Fatalf("got %v", s)
	}
	if s := (Announce{StockRatio: 0.05}).stock(); !near(s, 0.05) {
		t.Fatalf("got %v", s)
	}
}

func TestPlanRecentYearWindow(t *testing.T) {
	o, err := planOpts(url.Values{"monthly": {"1"}, "years": {"1"}, "k": {"2"}, "required": {"B:10"}}, 1)
	if err != nil || o.Years != 1 {
		t.Fatalf("僅有一年資料時應能選近一年：%v", err)
	}
	div := func(date string, cash float64) Div {
		return Div{Date: date, date: mustDay(date), Cash: cash, PreClose: 180}
	}
	// A 的資料日較早，跨過閏日仍要計入去年 6/29、本月兩筆，合計 40 元。
	v := &View{end: mustDay("2024-07-02"), Rows: []ViewRow{
		{Code: "A", Date: "2024-06-28", Close: ptr(100), Next: &Next{Date: "2024-07-05", Cash: 60},
			divs: []Div{div("2023-06-28", 5), div("2023-06-29", 3), div("2024-06-11", 14), div("2024-06-28", 23), div("2024-07-01", 9)}},
		{Code: "B", Date: "2024-07-02", Close: ptr(100), divs: []Div{div("2024-01-02", 2)}},
	}}
	p := buildPlan(v, o)
	// B 去年沒配息，仍須買滿 10 股。分散兩檔時 A 也需買 10 股。
	if p.Warn != "" || len(p.Holdings) != 2 || !near(p.Capital, 2000) {
		t.Fatalf("必選股或分散配置錯誤：%s，持股 %v", p.Warn, p.Holdings)
	}
	if !near(p.ByMonth[6], 400) || !near(p.ByMonth[1], 20) || !near(p.Annual, 420) {
		t.Fatalf("近一年實際除息的金額或入帳月份錯誤：%v", p.ByMonth)
	}
}

func TestPlanRecentYearCoverage(t *testing.T) {
	o := PlanOpts{Years: 1}
	r := ViewRow{Date: "2025-12-30", Close: ptr(100), mkts: []string{"上櫃"},
		divs: []Div{{Date: "2025-07-01", date: mustDay("2025-07-01"), Cash: 3, PreClose: 100}}}
	v := &View{end: mustDay("2026-01-02"), cov: map[string]map[int]time.Time{"上櫃": {2025: mustDay(r.Date)}}}
	if _, why := evalCandidate(v, &r, o); why == "" {
		t.Fatal("缺少視窗起點所在年度的資料應暫停試算")
	}
	v.cov["上櫃"][2024] = mustDay("2024-12-31")
	if _, why := evalCandidate(v, &r, o); why != "" {
		t.Fatalf("跨年時資料涵蓋到該市場收盤日即可：%s", why)
	}
	r.divs[0].Mixed = true
	if _, why := evalCandidate(v, &r, o); why != reasonPendingDetail {
		t.Fatalf("未拆出現金的權息應等候明細，得到 %q", why)
	}
	r.divs = nil
	r.Next = &Next{Date: "2026-01-06", Cash: 10}
	if _, why := evalCandidate(v, &r, o); why == "" {
		t.Fatal("只有預告、近一年沒有實際除息的標的不應入選")
	}
}

func TestPlanRecentYearExtraPayments(t *testing.T) {
	v := &View{end: mustDay("2024-02-29")}
	r := ViewRow{Close: ptr(100), divs: []Div{{date: mustDay("2023-02-28"), Mixed: true}}}
	for i := range 12 {
		date := mustDay("2023-03-01").AddDate(0, 0, i)
		r.divs = append(r.divs, Div{Date: day(date), date: date, Cash: 1})
	}
	r.divs = append(r.divs, Div{Date: day(v.end), date: v.end, Cash: 18})
	c, why := evalCandidate(v, &r, PlanOpts{Years: 1})
	if why != "" || c.Freq != 13 || !near(c.Est, 30) || len(c.Months) != 2 ||
		!near(c.Share[3], 0.4) || !near(c.Share[2], 0.6) {
		t.Fatalf("同月多筆及閏日特別股利應全部列入，不能攤平到每月：%s，%+v", why, c)
	}
	r.divs = append(r.divs, Div{date: v.end, Mixed: true})
	if _, why := evalCandidate(v, &r, PlanOpts{Years: 1}); why != reasonPendingDetail {
		t.Fatalf("近一年還有未拆出現金的權息，得到 %q", why)
	}
}

func TestPlanRecentYearETFPremium(t *testing.T) {
	v := &View{end: mustDay("2026-06-30")}
	r := ViewRow{Kind: "ETF", Close: ptr(40),
		divs: []Div{{Date: "2026-06-01", date: mustDay("2026-06-01"), Cash: 8, PreClose: 40}},
		dists: []ETFDist{
			{Date: "2026-06-01", Mix: &DistMix{Dividend: 50, Equalization: 50}},
			{Date: "2026-07-01", Overseas: true}, // 下一次的配息來源不影響近一年
		}}
	// 每股 4 元股利、4 元平準金。無論是否計入平準金，買 5000 股才達補充保費門檻。
	for include, want := range map[bool]float64{false: 10, true: 20} {
		c, why := evalCandidate(v, &r, PlanOpts{Years: 1, CountEq: include, NHI: nhiDeduct})
		if why != "" || !near(c.Est, want) || !near(c.lp, want-10*nhiRate) {
			t.Fatalf("計入平準金 %v，預估殖利率 %v，扣費後 %v，%s", include, c.Est, c.lp, why)
		}
		if c.maxShares() != 4999 || !near(holding(c, 5000).Premium, 20000*nhiRate) {
			t.Fatal("近一年模式應依每筆股利所得計算補充保費與股數上限")
		}
	}
}

func TestPlanRecentYearSwitchBack(t *testing.T) {
	v := &View{end: mustDay("2026-06-30")}
	for _, code := range []string{"A", "B", "C"} {
		r := ViewRow{Code: code, Close: ptr(100), byYear: map[int]*YearStat{}}
		for y := 2023; y <= 2026; y++ {
			date := time.Date(y, 6, 1, 0, 0, 0, 0, time.UTC)
			d := Div{Date: day(date), date: date, Cash: 4, PreClose: 100}
			if y == 2026 {
				d.Cash = 40
			}
			if code == "B" && y == 2023 {
				d.Cash = 1 // 配息不穩
			}
			if code == "C" {
				d.PreClose = 180 // 含息報酬為負
			}
			r.divs = append(r.divs, d)
			addYearDiv(r.byYear, d)
		}
		v.Rows = append(v.Rows, r)
	}
	o := PlanOpts{Years: 1, Monthly: 10, Spread: 1, NHI: nhiAvoid}
	if p := buildPlan(v, o); len(p.Candidates) != 3 || !near(p.Capital, 300) {
		t.Fatalf("近一年應保留三檔高股息，本金 %v，候選 %v", p.Capital, p.Candidates)
	}
	o.Years = 3
	p := buildPlan(v, o)
	if len(p.Candidates) != 1 || p.Candidates[0].Code != "A" || !near(p.Capital, 3000) {
		t.Fatalf("切回三年應恢復穩定配息篩選和中位數估算，本金 %v，候選 %v", p.Capital, p.Candidates)
	}
}
