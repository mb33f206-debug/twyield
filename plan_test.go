package main

import (
	"encoding/json"
	"maps"
	"math"
	"math/rand"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6*math.Max(1, math.Abs(b)) }

func TestSimplex(t *testing.T) {
	// 最大化 x+y，x ≤ 1、y ≤ 2、x+y ≤ 2.5：最佳值 2.5，只有第三條限制有影子價格 1
	z, dual := simplex([][]float64{{1, 0}, {0, 1}, {1, 1}}, []float64{1, 2, 2.5}, []float64{1, 1})
	if !near(z[0]+z[1], 2.5) || !near(dual[0], 0) || !near(dual[1], 0) || !near(dual[2], 1) {
		t.Fatalf("最佳解 %v，影子價格 %v", z, dual)
	}
	// 無界：回傳無界方向，沒有對偶解
	if z, dual := simplex([][]float64{{-1}}, []float64{1}, []float64{1}); dual != nil || len(z) != 1 || z[0] <= 0 {
		t.Fatalf("應該無界，got %v %v", z, dual)
	}
}

// denseLP 一次解整個候選池的線性規劃，當作比對的標準答案。
func denseLP(pool []Candidate, everyMonth bool, spread int, caps []float64) []float64 {
	if spread < 1 || spread > len(pool) {
		return nil
	}
	y, _, _ := solveDual(pool, everyMonth, spread, caps)
	return y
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
	// 原來各配置 100 元：B（11 元）進位成 10 股 110 元，A 只要 9 股 90 元就夠，B 少買一股是 99 元，不超過本金的一半。
	if !near(p.Capital, 200) || len(p.Compare) != 2 || p.Compare[1].Capital != p.Capital {
		t.Fatalf("進位後的本金與比較表不符：%v，%v", p.Capital, p.Compare)
	}
	if p.Warn != "" || len(p.Holdings) != 2 || p.Holdings[0].Shares != 10 || p.Holdings[1].Shares != 9 || p.Net < 12 {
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

func TestTopUpShares(t *testing.T) {
	for _, tc := range []struct {
		name          string
		price, n, max []int64
		want          int64
	}{
		{"只有 K 檔時放棄（要等額）", []int64{10, 12}, []int64{10, 9}, []int64{100, 100}, 0},
		{"補買第三檔、不限股數", []int64{10, 12, 7}, []int64{10, 9, 0}, []int64{100, 100, 100}, 222},
		{"第三檔碰到股數上限", []int64{10, 12, 7}, []int64{10, 9, 0}, []int64{10, 9, 1}, 0},
		{"補買第三檔", []int64{10, 12, 4}, []int64{10, 9, 0}, []int64{10, 9, 2}, 216},
		{"容量不足", []int64{10, 12, 4}, []int64{10, 9, 0}, []int64{10, 9, 1}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &shareRounder{price: tc.price, hi: tc.max, n: make([]int64, len(tc.n)), got: make([]float64, 1),
				income: make([][]float64, len(tc.n)), spread: 2}
			for i, n := range tc.n {
				r.income[i] = []float64{0}
				r.set(i, n)
			}
			if ok := r.topUp(); ok != (tc.want > 0) {
				t.Fatalf("可行性錯誤：%v", r.n)
			}
			if tc.want == 0 {
				return
			}
			for i, n := range r.n {
				if n > r.hi[i] || 2*r.price[i]*n > tc.want {
					t.Fatalf("超過上限：%v", r.n)
				}
			}
			if r.capital != tc.want {
				t.Fatalf("總額 = %d，預期 %d", r.capital, tc.want)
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
		want := denseLP(pool, true, k, caps)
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
		c, why := evalCandidate(v, &r, evalOpts{Years: 3, CountEq: include})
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
		t.Fatalf("配置 %v", y)
	}
	// 不限制：全部放最高的，1 ÷ (10%/12) = 120
	y = allocate(cands, false, 1, nil)
	if !near(y[0], 120) || !near(sum(y), 120) {
		t.Fatalf("配置 %v", y)
	}
	// 分散檔數比標的還多：做不到
	if y := allocate(cands, false, 4, nil); y != nil {
		t.Fatalf("配置 %v", y)
	}
}

func TestPlanCandidatesKeepsMonthlyPayer(t *testing.T) {
	// 240 檔年配股的殖利率都比月配的高，每個月各有 20 檔，前 80 名和每個月入帳最多的前 15 名都是年配股。
	// 月配的每個月都只入帳一點，但分散檔數多時常是補齊各月份最便宜的選擇，要留在候選池裡。
	var cands []Candidate
	for i := range 240 {
		c := cand(20 - float64(i)/24)
		c.Code = "A" + strconv.Itoa(i)
		c.Share[i%12] = 1
		cands = append(cands, c)
	}
	monthly := cand(5)
	monthly.Code = "M"
	for m := range 12 {
		monthly.Share[m] = 1.0 / 12
	}
	cands = append(cands, monthly)
	every := PlanOpts{EveryMonth: true}
	pool := addSteadyPayers(planCandidates(cands, every, 80), cands, every)
	if !slices.ContainsFunc(pool, func(c Candidate) bool { return c.Code == "M" }) {
		t.Fatalf("月配的標的不在候選池裡（池裡 %d 檔）", len(pool))
	}
	// 只看平均時用不到，不必加進來
	if pool := addSteadyPayers(planCandidates(cands, PlanOpts{}, 80), cands, PlanOpts{}); len(pool) != 80 {
		t.Fatalf("只看平均時候選池應該是 80 檔，實際 %d 檔", len(pool))
	}
}

// 避開補充保費、目標很高時每檔都有股數上限：前 80 檔和前 240 檔都湊不到，全部 300 檔才湊得到，不能回報湊不到。
func TestAllocationAvoidFallsBackToAllCandidates(t *testing.T) {
	var cands []Candidate
	for i := range 300 {
		c := cand(10 - float64(i)/100) // 每股一年配一次約 1 元，最多買 19999 股，每月最多領約 1666 元
		c.Code, c.Price = strconv.Itoa(i), 10
		c.pays = []payment{{cash: c.lp / 10, subj: c.lp / 10, raw: c.lp / 10}}
		cands = append(cands, c)
	}
	o := PlanOpts{Monthly: 420000, Spread: 5, NHI: nhiAvoid}
	cache := newPlanCache(Plan{PlanOpts: o, Candidates: cands})
	s := cache.allocation(o, 5).list[0]
	if s.amounts == nil || len(s.pool) != len(cands) {
		t.Fatalf("全部候選才湊得到，卻回報湊不到（候選池 %d 檔）", len(s.pool))
	}
	checkFeasible(t, 0, s.used, false, 5, capsFor(s.used, o), nil, s.amounts)
}

func TestAllocateEveryMonth(t *testing.T) {
	// A 只在 1–6 月入帳、殖利率 12%；B 只在 7–12 月、6%。每個月都要 1 元：A 50 元、B 100 元。
	a, b := cand(12), cand(6)
	for m := 0; m < 6; m++ {
		a.Share[m], b.Share[m+6] = 1.0/6, 1.0/6
	}
	y := allocate([]Candidate{a, b}, true, 1, nil)
	if !near(y[0], 50) || !near(y[1], 100) {
		t.Fatalf("配置 %v", y)
	}
	// 只有 A：7–12 月沒有入帳，做不到
	if y := allocate([]Candidate{a}, true, 1, nil); y != nil {
		t.Fatalf("配置 %v", y)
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
		t.Fatalf("配置 %v", y)
	}
	// 殖利率高的有上限時，先用滿再用低的：A 18% 最多 30（每月 0.45），剩下 0.55 用 B 6% 要 110。
	y = allocate([]Candidate{cand(18), cand(6)}, false, 1, []float64{30, math.Inf(1)})
	if !near(y[0], 30) || !near(y[1], 110) {
		t.Fatalf("配置 %v", y)
	}
	// 兩檔都只能放 30：每月最多 0.6，做不到
	if y := allocate([]Candidate{cand(12), cand(12)}, false, 1, []float64{30, 30}); y != nil {
		t.Fatalf("配置 %v", y)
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
	n, months := len(cands), periods(everyMonth)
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
		t.Fatalf("持股 %+v", h)
	}
	// 4000 股：單次剛好 2 萬，要扣 2.11%
	if h := holding(c, 4000); !near(h.Premium, 20000*nhiRate) {
		t.Fatalf("持股 %+v", h)
	}
	// 每一筆都要不到 2 萬：最多 3999 股
	if n := c.maxShares(); n != 3999 {
		t.Fatalf("股數上限 %d", n)
	}
	// 疑似分割換算後每股只算 2 元，但壓 2 萬時用沒換算的 5 元
	c.pays = []payment{{cash: 2, subj: 2, raw: 5}}
	if n := c.maxShares(); n != 3999 {
		t.Fatalf("股數上限 %d", n)
	}
	// 不用算補充保費的（例如只配海外所得）：不限
	if n := (Candidate{pays: []payment{{cash: 5}}}).maxShares(); n != -1 {
		t.Fatalf("股數上限 %d", n)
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
		t.Fatalf("事件 %v，錯誤 %v", ev, err)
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
	if want := ((20*1.1+1)/21 - 1) * 100; tr == nil || !near(*tr, want) {
		t.Fatalf("含息報酬應為 %.4f%%，得到 %v", want, deref(tr))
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
			t.Errorf("%s：判斷成 %v", s, got)
		}
	}
}

func TestMedian(t *testing.T) {
	if median([]float64{3, 1, 2}) != 2 || median([]float64{4, 1, 3, 2}) != 2.5 || median([]float64{7}) != 7 {
		t.Fatal("中位數算錯")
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
			t.Errorf("%v：一年 %d 次，應為 %d", c.dates, got, c.want)
		}
	}
}

func TestMixSubject(t *testing.T) {
	// 0056 有一次只公告股利 57%：沒說明的 43% 保守當作要算
	if s := (DistMix{Dividend: 57}).Subject(); !near(s, 100) {
		t.Fatalf("要算補充保費的比例 %v", s)
	}
	if s := (DistMix{Dividend: 18, Capital: 82}).Subject(); !near(s, 18) {
		t.Fatalf("要算補充保費的比例 %v", s)
	}
	if s := (DistMix{Interest: 30, Equalization: 70}).Subject(); !near(s, 30) {
		t.Fatalf("要算補充保費的比例 %v", s)
	}
}

func TestTotalReturnBigStockDividend(t *testing.T) {
	// 每股配 1 股（股數變兩倍），股價從 40 變 21：不是分割，要算得出來
	d := func(s string, cash, pre, stock float64) Div {
		return Div{Date: s, date: mustDay(s), Cash: cash, PreClose: pre, Stock: stock}
	}
	divs := []Div{d("2024-07-01", 0, 40, 1), d("2025-07-01", 1, 21, 0)}
	tr := totalReturn(divs, 2024, mustDay("2026-12-11"), 20)
	if want := ((20*2+2)/40.0 - 1) * 100; tr == nil || !near(*tr, want) {
		t.Fatalf("含息報酬應為 %.4f%%，得到 %v", want, deref(tr))
	}
	// 真的分割（股價變四分之一、沒有配股）：算不出來
	divs = []Div{d("2024-07-01", 1, 200, 0), d("2025-07-01", 0.3, 50, 0)}
	if tr := totalReturn(divs, 2024, mustDay("2026-12-11"), 50); tr != nil {
		t.Fatalf("分割時應算不出來，得到 %.1f%%", *tr)
	}
}

func TestAnnounceStock(t *testing.T) {
	if s := (Announce{StockRatio: 50}).stock(); !near(s, 0.05) {
		t.Fatalf("配股比例 %v", s)
	}
	if s := (Announce{StockRatio: 0.05}).stock(); !near(s, 0.05) {
		t.Fatalf("配股比例 %v", s)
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
	// B 去年沒配息，仍須買滿 10 股。分散兩檔時 B 少買一股（900 元）不能超過本金的一半，A 至少要買 8 股。
	if p.Warn != "" || len(p.Holdings) != 2 || !near(p.Capital, 1800) {
		t.Fatalf("必選股或分散配置錯誤：%s，持股 %v", p.Warn, p.Holdings)
	}
	if !near(p.ByMonth[6], 320) || !near(p.ByMonth[1], 20) || !near(p.Annual, 340) {
		t.Fatalf("近一年實際除息的金額或入帳月份錯誤：%v", p.ByMonth)
	}
}

func TestPlanRecentYearCoverage(t *testing.T) {
	o := evalOpts{Years: 1}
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
	c, why := evalCandidate(v, &r, evalOpts{Years: 1})
	if why != "" || c.Freq != 13 || !near(c.Est, 30) || len(c.Months) != 2 ||
		!near(c.Share[3], 0.4) || !near(c.Share[2], 0.6) {
		t.Fatalf("同月多筆及閏日特別股利應全部列入，不能攤平到每月：%s，%+v", why, c)
	}
	r.divs = append(r.divs, Div{date: v.end, Mixed: true})
	if _, why := evalCandidate(v, &r, evalOpts{Years: 1}); why != reasonPendingDetail {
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
		c, why := evalCandidate(v, &r, evalOpts{Years: 1, CountEq: include})
		c.setLP(nhiDeduct)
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

// 入帳月份：ETF 用集保公布的發放日，查不到或格式不對時跟股票一樣用除息的下個月。
// 疑似股票分割前的配息要換算成現在的股數，殖利率、入帳月份的比例和配息組成都用換算後的金額。
func TestPlanPayMonthsAndSplit(t *testing.T) {
	v := &View{end: mustDay("2026-06-30")}
	div := func(date string, cash, pre float64) Div {
		return Div{Date: date, date: mustDay(date), Cash: cash, PreClose: pre}
	}
	etf := ViewRow{Kind: "ETF", Close: ptr(20),
		divs: []Div{div("2025-09-02", 0.3, 20), div("2026-03-03", 0.3, 20), div("2026-06-02", 0.3, 20)},
		dists: []ETFDist{
			{Date: "2025-09-02", Pay: "2025-10-15"}, // 下個月發放
			{Date: "2026-03-03", Pay: "2026-03-27"}, // 同一個月發放
			{Date: "2026-06-02", Pay: "不是日期"},       // 退回除息的下個月：7 月
		}}
	c, why := evalCandidate(v, &etf, evalOpts{Years: 1})
	if why != "" || !slices.Equal(c.Months, []int{3, 7, 10}) || !near(c.Share[2], 1.0/3) || !near(c.Share[9], 1.0/3) {
		t.Fatalf("ETF 入帳月份應依發放日：%s，%v，%v", why, c.Months, c.Share)
	}

	// 股票去年 9 月除息前 400 元（現價 100，疑似一拆四）配 8 元，換算成現在的股數是 2 元；
	// 3 月的 2 元、5 月的 3 元（除息前 120 元，不是分割）照現價算。殖利率 (2+2+3)/100 = 7%。
	stock := ViewRow{Close: ptr(100),
		divs: []Div{div("2025-09-01", 8, 400), div("2026-03-02", 2, 100), div("2026-05-04", 3, 120)}}
	c, why = evalCandidate(v, &stock, evalOpts{Years: 1})
	if why != "" || !near(c.CurYield, 7) || !strings.Contains(c.Note, "分割") {
		t.Fatalf("分割前的配息要換算成現在的股數：%s，殖利率 %v，%q", why, c.CurYield, c.Note)
	}
	if !near(c.Share[9], 2.0/7) || !near(c.Share[3], 2.0/7) || !near(c.Share[5], 3.0/7) {
		t.Fatalf("入帳月份的比例要用換算後的金額：%v", c.Share)
	}

	// ETF 一拆四：分割前每股 2 元全是收益平準金（換算後 0.5 元），分割後 0.5 元全是股利。
	// 用換算後的金額加權，平準金占一半，扣掉後殖利率 (0.5+0.5)/20 × 50% = 2.5%（沒換算會變成平準金占 80%、剩 1%）。
	mixed := ViewRow{Kind: "ETF", Close: ptr(20),
		divs: []Div{div("2025-12-01", 2, 80), div("2026-06-01", 0.5, 20)},
		dists: []ETFDist{
			{Date: "2025-12-01", Mix: &DistMix{Equalization: 100}},
			{Date: "2026-06-01", Mix: &DistMix{Dividend: 100}},
		}}
	c, why = evalCandidate(v, &mixed, evalOpts{Years: 1})
	if why != "" || !near(c.CurYield, 5) || !near(c.Est, 2.5) {
		t.Fatalf("配息組成要用換算後的金額加權：%s，殖利率 %v，扣平準金後 %v", why, c.CurYield, c.Est)
	}
}

// 拿掉零頭後本金多超過 0.1% 時要保留零頭：A 每月都配、12 月少一點，B 只在 12 月配。
// 最佳解用 0.04% 的 B 補 12 月；拿掉 B 就得多買 1% 的 A。
func TestSolveRejectsCostlyPrune(t *testing.T) {
	a := Candidate{Code: "A", Price: 10, lp: 6}
	for m := range a.Share {
		a.Share[m] = 1 / 11.99
	}
	a.Share[11] = 0.99 / 11.99
	b := Candidate{Code: "B", Price: 10, lp: 12}
	b.Share[11] = 1
	o := PlanOpts{Monthly: 1, EveryMonth: true, NHI: nhiDeduct}
	used, y := solve([]Candidate{a, b}, o, 1)
	if len(used) != 2 || len(y) != 2 || !near(y[0], 11.99/0.06) || y[1] <= 0 || y[1] > sum(y)*0.01 {
		t.Fatalf("零頭 B 要保留：%v %v", used, y)
	}
}

// 補充保費在那一筆入帳的月份扣：ETF 每個月配 0.2 元，只有 5 月除息（6 月入帳）那次全是股利、其他都是資本利得。
// 每個月都要入帳時，6 月扣掉自己那筆的保費後也要達標；舊版把保費依現金比例攤到 12 個月，6 月實際少了約 1.9%。
func TestPlanPremiumInItsMonth(t *testing.T) {
	v := &View{end: mustDay("2026-06-30")}
	r := ViewRow{Code: "00900", Kind: "ETF", Date: "2026-06-30", Close: ptr(20)}
	for m := range 12 {
		date := time.Date(2025, time.Month(7+m), 15, 0, 0, 0, 0, time.UTC)
		mix := &DistMix{Capital: 100}
		if date.Month() == time.May {
			mix = &DistMix{Dividend: 100}
		}
		r.divs = append(r.divs, Div{Date: day(date), date: date, Cash: 0.2, PreClose: 20})
		r.dists = append(r.dists, ETFDist{Date: day(date), Mix: mix})
	}
	v.Rows = []ViewRow{r}
	o := PlanOpts{Monthly: 30000, Years: 1, Spread: 1, NHI: nhiDeduct, EveryMonth: true}
	p := buildPlan(v, o)
	if p.Capital <= 0 || len(p.Holdings) != 1 {
		t.Fatalf("應該湊得出來：%s", p.Warn)
	}
	h := p.Holdings[0]
	june := float64(h.Shares) * 0.2 // 6 月入帳的那一筆，全部要算保費
	if june < nhiThreshold || june*(1-nhiRate) < o.Monthly*(1-1e-9) {
		t.Fatalf("6 月入帳 %.0f 元，扣掉保費後 %.0f 元，不到每月 %.0f 元", june, june*(1-nhiRate), o.Monthly)
	}
	if !near(p.ByMonth[5], june*(1-nhiRate)) || !near(p.ByMonth[0], june) || !near(p.Premium, june*nhiRate) {
		t.Fatalf("各月入帳要在 6 月扣保費：%v，保費 %v", p.ByMonth, p.Premium)
	}
	// 網頁的月份圖逐檔列出 holdings[].byMonth，加起來要等於長條（byMonth）。
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ByMonth  [12]float64 `json:"byMonth"`
		Holdings []struct {
			ByMonth [12]float64 `json:"byMonth"`
		} `json:"holdings"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for m := range 12 {
		total := 0.0
		for _, h := range got.Holdings {
			total += h.ByMonth[m]
		}
		if !near(total, got.ByMonth[m]) {
			t.Fatalf("%d 月：各檔合計 %v，長條 %v", m+1, total, got.ByMonth[m])
		}
	}
}

// 扣保費時壓得住 2 萬的改成壓在 2 萬以下（capSmall）。A 每股配 10 元、B 配 9.9 元，都是一年一次、股價 100 元。
// 一年要領 6 萬：全部買 A 要扣保費，本金 613,000；B 買到 2020 股（19,998 元，不扣保費）、其他買 A 只要 610,700。
// 一年只要領 2.4 萬、B 換成配 9.7 元：A 扣保費比 B 壓 2 萬划算，只壓一半會停在全部買 A（245,200）；
// 兩檔都壓 2 萬（A 1999 股、B 414 股）才是最便宜的 241,300。
func TestPlanCapsSmallHoldings(t *testing.T) {
	div := func(date string, cash float64) Div {
		return Div{Date: date, date: mustDay(date), Cash: cash, PreClose: 100}
	}
	view := func(b float64) *View {
		return &View{end: mustDay("2026-06-30"), Rows: []ViewRow{
			{Code: "A", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-03-02", 10)}},
			{Code: "B", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-04-01", b)}},
		}}
	}
	shares := func(p *Plan) map[string]int {
		m := map[string]int{}
		for _, h := range p.Holdings {
			m[h.Code] = h.Shares
		}
		return m
	}
	for _, tc := range []struct {
		name    string
		b       float64
		monthly float64
		capital float64
		shares  map[string]int
	}{
		{"大的扣保費、小的壓 2 萬", 9.9, 5000, 610700, map[string]int{"A": 4087, "B": 2020}},
		{"全部壓 2 萬", 9.7, 2000, 241300, map[string]int{"A": 1999, "B": 414}},
	} {
		o := PlanOpts{Monthly: tc.monthly, Years: 1, Spread: 1, NHI: nhiDeduct}
		p := buildPlan(view(tc.b), o)
		if p.Warn != "" || !near(p.Capital, tc.capital) || !maps.Equal(shares(p), tc.shares) {
			t.Fatalf("%s：本金 %v，持股 %v，%s", tc.name, p.Capital, shares(p), p.Warn)
		}
		if p.Net < o.Monthly*12*(1-1e-9) {
			t.Fatalf("%s：一年實領 %v 不到目標", tc.name, p.Net)
		}
		for _, h := range p.Holdings {
			if h.MaxSubj < nhiThreshold && h.Premium != 0 || h.MaxSubj >= nhiThreshold && !near(h.Premium, h.MaxSubj*nhiRate) {
				t.Fatalf("%s：%s 保費 %v，單次 %v", tc.name, h.Code, h.Premium, h.MaxSubj)
			}
		}
	}
}

// testStock 是測試用的股票：每次配 cash 元，dates 是除息日（nil 表示 2025-07 到 2026-06 每月 10 日都配）。
type testStock struct {
	code  string
	price float64
	cash  float64
	dates []string
}

// stockView 用 testStock 建一份 2026-06-30 收盤的 View，除息前的收盤價就是現價。
func stockView(rows []testStock) *View {
	v := &View{end: mustDay("2026-06-30")}
	for _, x := range rows {
		dates := x.dates
		if dates == nil { // 月配
			for m := range 12 {
				dates = append(dates, day(time.Date(2025, time.Month(7+m), 10, 0, 0, 0, 0, time.UTC)))
			}
		}
		r := ViewRow{Code: x.code, Kind: "股票", Date: "2026-06-30", Close: ptr(x.price)}
		for _, d := range dates {
			r.divs = append(r.divs, Div{Date: d, date: mustDay(d), Cash: x.cash, PreClose: x.price})
		}
		v.Rows = append(v.Rows, r)
	}
	return v
}

// 每一個連續解都換成整數股，取本金最少的（rounded）。8 檔、每個月都要入帳、K=6、每月只要 50 元：
// capSmall 讓連續解從 16,158.8 降到 15,817.9，換成整數股卻從 15,359.02 變成 15,769；兩個都要換整數股比。
func TestPlanRoundsEveryChoice(t *testing.T) {
	v := stockView([]testStock{
		{"S0", 117.86, 3.36, []string{"2025-07-10", "2026-01-10"}},
		{"S1", 53.99, 3.02, []string{"2026-04-10"}},
		{"S2", 159.24, 0.92, nil},
		{"S3", 201.88, 3.29, []string{"2025-09-10", "2025-12-10", "2026-03-10", "2026-06-10"}},
		{"S4", 58.36, 1.72, []string{"2025-12-10", "2026-06-10"}},
		{"S5", 255.78, 1.36, nil},
		{"S6", 23.01, 0.47, []string{"2025-08-10", "2025-11-10", "2026-02-10", "2026-05-10"}},
		{"S7", 119.42, 0.94, []string{"2025-07-10", "2025-10-10", "2026-01-10", "2026-04-10"}},
	})
	o := PlanOpts{Monthly: 50, Years: 1, Spread: 6, NHI: nhiDeduct, EveryMonth: true}
	p := buildPlan(v, o)
	c := v.planFor(o).allocation(o, o.Spread)
	if len(c.list) < 2 {
		t.Fatalf("capSmall 應該找到比較便宜的連續解，另外留著原本的：%d 個", len(c.list))
	}
	for i, s := range c.list {
		if q := roundPortfolio(s.used, s.amounts, o, o.Spread); len(q.Holdings) > 0 && q.Capital < p.Capital {
			t.Fatalf("第 %d 個連續解換成整數股 %.0f，比結果 %.0f 便宜", i, q.Capital, p.Capital)
		}
	}
	if math.Abs(p.Capital-15359.02) > 0.005 {
		t.Fatalf("本金 %.2f，應該是 capSmall 之前的解換成整數股的 15,359.02", p.Capital)
	}
	checkRounded(t, p.portfolio, o, o.Spread)
	// 整數股的結果存在快取裡，回傳的是複本：buildPlan 填占比、排序（之後在鎖外編碼）不會改到快取
	cache := v.planFor(o)
	q, _ := cache.rounded(o, o.Spread)
	q.Holdings[0].Shares = -1
	if r, _ := cache.rounded(o, o.Spread); r.Holdings[0].Shares == -1 {
		t.Fatal("rounded 應該回傳 Holdings 的複本")
	}
}

// capSmall 每一步都要換整數股比：S1 必選 5231 股，超過壓 2 萬的上限。最後「其他全部都壓」那一步的連續解
// 只便宜浮點誤差（1.8e-16），換成整數股卻比前一步貴 147 元；只比最後一步時本金是 4,305,293.44。
func TestPlanRoundsEveryCapSmallStep(t *testing.T) {
	v := stockView([]testStock{
		{"S0", 141.07, 10.57, []string{"2025-10-10"}},
		{"S1", 296.49, 4.48, []string{"2025-08-10", "2025-11-10", "2026-02-10", "2026-05-10"}},
		{"S2", 293.21, 11.52, []string{"2025-12-10", "2026-06-10"}},
		{"S3", 239.73, 5.9, []string{"2025-08-10", "2025-11-10", "2026-02-10", "2026-05-10"}},
		{"S4", 26.96, 0.17, nil},
	})
	o := PlanOpts{Monthly: 13573, EveryMonth: true, Years: 1, Spread: 2, NHI: nhiDeduct, Required: map[string]int{"S1": 5231}}
	p := buildPlan(v, o)
	if p.Warn != "" || p.Capital > 4305146.43+0.005 {
		t.Fatalf("本金 %.2f（%s），應該不超過前一步換成整數股的 4,305,146.43", p.Capital, p.Warn)
	}
	checkRounded(t, p.portfolio, o, o.Spread)
}

// near 採用後，最後「全部都壓」的連續解只跟它一樣便宜（不是更便宜），換成整數股卻比較便宜：也要換整數股比。
// S6 只超過上限一點先壓，S7 等到全部都壓才壓；只比更便宜的會是 3,050,164（S7 扣保費）。
func TestPlanRoundsTiedCapSmallStep(t *testing.T) {
	v := stockView([]testStock{
		{"S0", 160, 11.38, []string{"2025-10-10"}},
		{"S1", 156, 12.15, []string{"2025-10-10"}},
		{"S2", 120, 6.82, []string{"2025-10-10"}},
		{"S3", 25, 0.97, []string{"2025-08-10"}},
		{"S4", 32, 0.11, nil},
		{"S5", 70, 0.81, []string{"2025-08-10", "2025-11-10", "2026-02-10", "2026-05-10"}},
		{"S6", 277, 5.51, []string{"2025-09-10", "2025-12-10", "2026-03-10", "2026-06-10"}},
		{"S7", 79, 1.77, []string{"2025-07-10", "2026-01-10"}},
	})
	o := PlanOpts{Monthly: 3495, EveryMonth: true, Years: 1, Spread: 3, NHI: nhiDeduct}
	p := buildPlan(v, o)
	if p.Warn != "" || math.Abs(p.Capital-3050117) > 0.005 {
		t.Fatalf("本金 %.2f（%s），應該是 3,050,117", p.Capital, p.Warn)
	}
	checkRounded(t, p.portfolio, o, o.Spread)
}

// capSmall 沒採用、但只貴一點的連續解也要換整數股比：A 一年配一次、B 殖利率比較低，K=1、平均每月 2,679 元。
// 不壓時全部買 A（扣保費），連續解 453,494.07、整數股 453,726；全部都壓時 A 壓到上限、不足的用 B 補，
// 連續解貴 0.04%（453,679.86），換成整數股卻比較便宜：本金 453,713.54。
func TestPlanRoundsRejectedCapSmallStep(t *testing.T) {
	v := stockView([]testStock{
		{"A", 273, 19.77, []string{"2025-09-10"}},
		{"B", 197.54, 13.52, []string{"2025-12-10"}},
	})
	o := PlanOpts{Monthly: 2679, Years: 1, Spread: 1, NHI: nhiDeduct}
	p := buildPlan(v, o)
	if p.Warn != "" || math.Abs(p.Capital-453713.54) > 0.005 {
		t.Fatalf("本金 %.2f（%s），應該是 453,713.54", p.Capital, p.Warn)
	}
	checkRounded(t, p.portfolio, o, o.Spread)
}

// 避開補充保費時重挑大池子（solved），兩個連續解都換成整數股比。第一組大池子的連續解比較便宜，
// 換成整數股卻是原本的池子便宜（只留大池子會多 0.33%）；第二組相反（只留比較便宜的連續解會多 0.016%）。
func TestPlanAvoidKeepsBothPools(t *testing.T) {
	for _, tc := range []struct {
		rows    []testStock
		monthly float64
		want    float64
	}{
		{[]testStock{
			{"S0", 93.38, 1.94, []string{"2025-07-10", "2026-01-10"}},
			{"S1", 85.72, 2.62, []string{"2025-07-10", "2026-01-10"}},
			{"S2", 52.96, 1.62, []string{"2025-08-10", "2026-02-10"}},
			{"S3", 139.24, 0.71, nil},
			{"S4", 162.62, 1.85, []string{"2025-09-10", "2025-12-10", "2026-03-10", "2026-06-10"}},
		}, 100, 39016.20},
		{[]testStock{
			{"S0", 86.4, 4.51, []string{"2025-12-10"}},
			{"S1", 91.21, 5.78, []string{"2025-08-10"}},
			{"S2", 78.55, 0.51, nil},
		}, 300, 92403.55},
	} {
		o := PlanOpts{Monthly: tc.monthly, Years: 1, Spread: 2, NHI: nhiAvoid, EveryMonth: true}
		all := buildPlan(stockView(tc.rows), o).Candidates
		small := byEst(all)[:2] // 原本的池子只有殖利率最高的兩檔：兩檔都用到（超過一半），從全部候選重挑
		cache := &planCache{base: Plan{Candidates: all, PlanOpts: o}, pool: small, narrow: small,
			solutions: map[int]choices{}, targets: map[targetKey]choices{}, rounds: map[targetKey]rounding{}}
		if got, _ := cache.rounded(o, 2); math.Abs(got.Capital-tc.want) > 0.005 {
			t.Fatalf("每月 %.0f 元：本金 %.2f，應該是 %.2f", tc.monthly, got.Capital, tc.want)
		}
	}
}

// 全部都壓 2 萬時，必選股數超過上限的不壓（壓了一定湊不到）。A、C 每股配 10 元、B 配 9.7 元，一年一次、股價 100 元，
// C 必選 2100 股（壓 2 萬最多 1999 股）、每月 4000 元：A 壓到 1999 股、C 扣保費補足，本金 486,100。
func TestPlanCapsAllSkipsBigRequired(t *testing.T) {
	div := func(date string, cash float64) Div {
		return Div{Date: date, date: mustDay(date), Cash: cash, PreClose: 100}
	}
	v := &View{end: mustDay("2026-06-30"), Rows: []ViewRow{
		{Code: "A", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-03-02", 10)}},
		{Code: "B", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-04-01", 9.7)}},
		{Code: "C", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-05-04", 10)}},
	}}
	o := PlanOpts{Monthly: 4000, Years: 1, Spread: 1, NHI: nhiDeduct, Required: map[string]int{"C": 2100}}
	p := buildPlan(v, o)
	got := map[string]int{}
	for _, h := range p.Holdings {
		got[h.Code] = h.Shares
	}
	if p.Warn != "" || !near(p.Capital, 486100) || !maps.Equal(got, map[string]int{"A": 1999, "C": 2862}) {
		t.Fatalf("本金 %v，持股 %v，%s", p.Capital, got, p.Warn)
	}
	checkRounded(t, p.portfolio, o, o.Spread)
}

// capSmall 也試只超過上限一點的：A 半年配、B 一年配、C 殖利率低，K=2。每月 6,500 元時不壓 A、B 各 40 萬，
// A 只超過上限（3,999 股）0.13%；B 遠超過上限，全部都壓又要用到 C，比較貴。A 壓在 2 萬以下、B 扣保費，
// 各買一半，本金 792,300（不壓是 800,900）。每月 6,620 元時 A 超過 1.98%，壓到上限、不扣保費後一年領的
// 還是不比現在少（a × lp ≤ 上限 × Est），也要壓，不足的用 C 補：本金 807,300（不壓是 815,700）。
func TestPlanCapsNearCap(t *testing.T) {
	for _, tc := range []struct{ monthly, want float64 }{{6500, 792300}, {6620, 807300}} {
		v := stockView([]testStock{
			{"A", 100, 5, []string{"2025-09-10", "2026-03-10"}},
			{"B", 100, 9.9, []string{"2025-11-10"}},
			{"C", 100, 9, []string{"2026-01-10"}},
		})
		o := PlanOpts{Monthly: tc.monthly, Years: 1, Spread: 2, NHI: nhiDeduct}
		p := buildPlan(v, o)
		if p.Warn != "" || math.Abs(p.Capital-tc.want) > 0.005 {
			t.Fatalf("每月 %.0f 元：本金 %.2f（%s），應該是 %.2f", tc.monthly, p.Capital, p.Warn, tc.want)
		}
		for _, h := range p.Holdings {
			if h.Code == "A" && (!h.capped || h.Shares > h.maxShares()) {
				t.Fatalf("每月 %.0f 元：A 應該壓在 2 萬以下：%d 股（上限 %d）", tc.monthly, h.Shares, h.maxShares())
			}
		}
		checkRounded(t, p.portfolio, o, o.Spread)
	}
}

// 壓了只超過一點的之後，別檔的金額會跟著變，要再找一次：K=6、每月 26,792 元，S2 超過上限 1.1%、
// S3 超過 2.4%（壓了領得比較少）；壓 S2 之後 S3 只超過 2.0%，也壓，本金 5,201,443.93（只試一次是 5,208,073.88）。
func TestPlanCapsNearAgain(t *testing.T) {
	v := stockView([]testStock{
		{"S0", 94.2, 6.24, []string{"2026-05-10"}},
		{"S1", 84.82, 4.12, []string{"2026-01-10"}},
		{"S2", 295.4, 6.85, []string{"2025-08-10", "2025-11-10", "2026-02-10", "2026-05-10"}},
		{"S3", 125.13, 2.94, []string{"2025-08-10"}},
		{"S4", 179.39, 3.02, []string{"2025-12-10"}},
		{"S5", 34.74, 0.21, nil},
		{"S6", 263.14, 18.87, []string{"2026-01-10"}},
	})
	o := PlanOpts{Monthly: 26792, Years: 1, Spread: 6, NHI: nhiDeduct}
	p := buildPlan(v, o)
	if p.Warn != "" || math.Abs(p.Capital-5201443.93) > 0.005 {
		t.Fatalf("本金 %.2f（%s），應該是 5,201,443.93", p.Capital, p.Warn)
	}
	checkRounded(t, p.portfolio, o, o.Spread)
}

// 窄池守門（solved）比的是 capSmall 之前的本金，所以兩個池子都要 capSmall 再比。A 每月都配、12 月少一點（全部要算保費），
// B 只在 12 月配，M 月配、一半要算保費，只在整個池子裡。守門選了窄池（A + 零頭 B）；整個池子 capSmall 後 M 不扣保費，比較便宜。
func TestPlanNarrowPoolAfterCapSmall(t *testing.T) {
	mk := func(code string, price, est, taxable float64, share [12]float64) Candidate {
		c := Candidate{Code: code, Price: price, Est: est, CurYield: est, Taxable: taxable, Share: share, subjShare: share}
		for m, s := range share {
			if s > 0 {
				cash := price * est / 100 * s
				c.pays = append(c.pays, payment{cash: cash, subj: cash * taxable, raw: cash * taxable, month: m})
			}
		}
		c.setLP(nhiDeduct)
		return c
	}
	var even, mostly, dec [12]float64
	for m := range 12 {
		even[m] = 1.0 / 12
		mostly[m] = 1 / 11.99
	}
	mostly[11] = 0.99 / 11.99
	dec[11] = 1
	a := mk("A", 100, 6/(1-nhiRate), 1, mostly)
	b := mk("B", 100, 12/(1-nhiRate), 1, dec)
	m := mk("M", 10, 6/(1-nhiRate/2), 0.5, even)
	narrow, full := []Candidate{a, b}, []Candidate{a, b, m}
	o := PlanOpts{Monthly: 30000, EveryMonth: true, Spread: 1, NHI: nhiDeduct}
	cache := &planCache{base: Plan{Candidates: full}, pool: full, narrow: narrow,
		solutions: map[int]choices{}, targets: map[targetKey]choices{}, rounds: map[targetKey]rounding{}}
	if pre := cache.solved(o, 1).list[0]; len(pre.pool) != len(narrow) {
		t.Fatalf("這個例子守門應該選窄池，選了 %d 檔的池子", len(pre.pool))
	}
	used, y := solve(full, o, 1)
	steps := capSmall(solution{pool: full, used: used, amounts: y}, o, 1)
	if len(steps) == 0 {
		t.Fatal("整個池子 capSmall 後應該比較便宜")
	}
	alt := steps[len(steps)-1]
	want := roundPortfolio(alt.used, alt.amounts, o, 1)
	got, size := cache.rounded(o, 1)
	if want.Capital <= 0 || got.Capital <= 0 || got.Capital > want.Capital || size != len(full) {
		t.Fatalf("整個池子 capSmall 後 %.0f，結果 %.0f（%d 檔的池子）", want.Capital, got.Capital, size)
	}
}

// 快取滿了拿掉最久沒用到的：有必選股的請求要再算取消必選的 AutoCapital，不能把自己（剛加入的或剛用到的）擠掉。
func TestPlanForKeepsRecentlyUsed(t *testing.T) {
	div := func(date string, cash float64) Div {
		return Div{Date: date, date: mustDay(date), Cash: cash, PreClose: 100}
	}
	v := &View{end: mustDay("2026-06-30"), Rows: []ViewRow{
		{Code: "A", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-03-02", 10)}},
		{Code: "B", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-04-01", 9)}},
	}}
	other := func(i int) PlanOpts {
		return PlanOpts{Monthly: 1000, Years: 1, Spread: 1, NHI: nhiDeduct, Exclude: map[string]bool{strconv.Itoa(i): true}}
	}
	o := PlanOpts{Monthly: 1000, Years: 1, Spread: 1, NHI: nhiDeduct, Required: map[string]int{"B": 10}}
	auto := o
	auto.Required = nil
	check := func(when string) {
		t.Helper()
		if p := buildPlan(v, o); p.Warn != "" || p.AutoCapital <= 0 {
			t.Fatalf("%s：應該算得出 AutoCapital：%v %s", when, p.AutoCapital, p.Warn)
		}
		if v.planning[o.planKey()] == nil || v.planning[auto.planKey()] == nil || len(v.planning) > planSlots || len(v.planOrder) != len(v.planning) {
			t.Fatalf("%s：快取應該留著這次和取消必選的設定（共 %d 份，順序記了 %d 份）", when, len(v.planning), len(v.planOrder))
		}
	}
	for i := range planSlots - 1 {
		buildPlan(v, other(i))
	}
	check("剛加入")
	// 先算取消必選的、再算有必選的，再塞滿其他設定：只照加入先後拿掉時，再算一次會在算 AutoCapital 時把自己擠掉
	v.planning, v.planOrder = nil, nil
	buildPlan(v, auto)
	buildPlan(v, o)
	for i := range planSlots - 1 {
		buildPlan(v, other(i))
	}
	check("剛用到")
}

// 湊不出來時的說明：每個月都有人配息卻湊不到，是補充保費的股數上限造成的；有月份沒人配息就要改用平均每月。
func TestPlanInfeasibleWarnings(t *testing.T) {
	div := func(date string, cash float64) Div {
		return Div{Date: date, date: mustDay(date), Cash: cash, PreClose: 100}
	}
	v := &View{end: mustDay("2026-06-30"), Rows: []ViewRow{
		// 每股一次配 10 元，壓在 2 萬以下最多買 1999 股，兩檔合計每月最多領約 3332 元。
		{Code: "A", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-03-02", 10)}},
		{Code: "B", Date: "2026-06-30", Close: ptr(100), divs: []Div{div("2026-04-01", 10)}},
	}}
	p := buildPlan(v, PlanOpts{Monthly: 100000, Years: 1, Spread: 1, NHI: nhiAvoid})
	if !strings.HasPrefix(p.Warn, "每筆壓在 2 萬以下時") {
		t.Fatalf("股數上限造成湊不到，得到 %q", p.Warn)
	}
	p = buildPlan(v, PlanOpts{Monthly: 100, Years: 1, Spread: 1, NHI: nhiAvoid, EveryMonth: true})
	if !strings.HasPrefix(p.Warn, "這些標的湊不出每個月都有入帳的組合") {
		t.Fatalf("只有 4、5 月入帳，得到 %q", p.Warn)
	}
}

func TestPayFreqRecentGaps(t *testing.T) {
	dates := func(ds ...string) []time.Time {
		var out []time.Time
		for _, d := range ds {
			out = append(out, mustDay(d))
		}
		return out
	}
	for _, c := range []struct {
		name  string
		dates []time.Time
		want  int
	}{
		// 7 月、11 月的半年配：間隔一長一短，三年五個間隔的中位數會是短的那個，舊版當成一年三次
		{"半年配間隔不平均", dates("2024-07-16", "2024-11-18", "2025-07-16", "2025-11-18", "2026-07-16", "2026-11-17"), 2},
		{"季配改月配", dates("2024-01-15", "2024-04-15", "2024-07-15", "2024-10-15", "2025-01-15", "2025-04-15", "2025-07-15",
			"2025-10-15", "2026-01-15", "2026-04-15", "2026-07-15", "2026-08-14", "2026-09-15", "2026-10-15", "2026-11-16"), 12},
		{"年配加一次特別股利", dates("2024-09-05", "2025-08-28", "2025-12-03", "2026-08-27"), 1},
		{"季配", dates("2025-03-18", "2025-06-17", "2025-09-16", "2025-12-16", "2026-03-17", "2026-06-16"), 4},
	} {
		if got := payFreq(c.dates); got != c.want {
			t.Errorf("%s：一年 %d 次，應為 %d", c.name, got, c.want)
		}
	}
}

// 季配現金、另外每年 11 月只配股：只配股的要用它自己的頻率挑，400 天裡的兩次只算最近一次。
func TestPlanDividendsStockOnlyOncePerYear(t *testing.T) {
	end := mustDay("2026-12-11")
	r := ViewRow{}
	for _, d := range []string{"2025-11-20", "2025-12-15", "2026-03-16", "2026-06-15", "2026-09-15", "2026-11-20"} {
		div := Div{Date: d, date: mustDay(d), Cash: 1, PreClose: 100}
		if d[5:] == "11-20" {
			div.Cash, div.Stock = 0, 0.05
		}
		r.divs = append(r.divs, div)
	}
	recent, stockOnly, freq := r.planDividends(end.AddDate(0, 0, -400), end, false)
	if freq != 4 || len(recent) != 4 || len(stockOnly) != 1 {
		t.Fatalf("一年配 %d 次，現金 %d 筆，只配股 %d 筆（應為 4、4、1）", freq, len(recent), len(stockOnly))
	}
}

// 含息報酬到 2.2 倍才放棄，比試算換算配息的 likelySplit（兩倍）寬：除息前 104 元、現價 50 元（腰斬），
// 試算的殖利率已經保守換算，含息報酬仍要算出負的，讓「賺股息、賠價差」擋下（真實資料裡多半是大跌，不是分割）。
func TestTotalReturnSplitThreshold(t *testing.T) {
	end := mustDay("2026-12-11")
	divs := []Div{{Date: "2025-06-02", date: mustDay("2025-06-02"), Cash: 3, PreClose: 104}}
	if !likelySplit(104, 50) {
		t.Fatal("除息前 104 元、現價 50 元時試算要換算配息")
	}
	if tr := totalReturn(divs, 2025, end, 50); tr == nil || *tr >= 0 {
		t.Fatalf("腰斬要算出負的含息報酬，得到 %v", deref(tr))
	}
	if tr := totalReturn(divs, 2025, end, 45); tr != nil {
		t.Fatalf("差 2.2 倍以上算不出來，得到 %.1f%%", *tr)
	}
}

// ETF 有配息紀錄、但都沒有配息來源時，補充保費全部都要算，要附上說明。
func TestPlanNoteMissingMix(t *testing.T) {
	v := &View{end: mustDay("2026-06-30")}
	r := ViewRow{Kind: "ETF", Close: ptr(20),
		divs: []Div{{Date: "2026-03-02", date: mustDay("2026-03-02"), Cash: 0.3, PreClose: 20},
			{Date: "2026-06-01", date: mustDay("2026-06-01"), Cash: 0.3, PreClose: 20}},
		dists: []ETFDist{{Date: "2026-03-02"}, {Date: "2026-06-01"}}}
	c, why := evalCandidate(v, &r, evalOpts{Years: 1})
	if why != "" || c.Taxable != 1 || !strings.Contains(c.Note, "查不到配息來源") {
		t.Fatalf("沒有配息來源時要說明補充保費全部都算：%s，%v，%q", why, c.Taxable, c.Note)
	}
	r.dists[1].Overseas = true // 只配海外所得：不用算補充保費，也就不用說明
	if c, _ := evalCandidate(v, &r, evalOpts{Years: 1}); strings.Contains(c.Note, "查不到配息來源") {
		t.Fatalf("海外所得不用說明：%q", c.Note)
	}
}

func TestYearsBack(t *testing.T) {
	for _, c := range []struct {
		from string
		n    int
		want string
	}{
		{"2026-12-11", 1, "2025-12-11"},
		{"2028-02-29", 1, "2027-02-28"}, // 近一年從 2027-03-01 算起，總表和試算一致
		{"2028-02-29", 4, "2024-02-29"},
		{"2028-02-29", 5, "2023-02-28"},
	} {
		if got := day(yearsBack(mustDay(c.from), c.n)); got != c.want {
			t.Errorf("%s 往前 %d 年：%s，應為 %s", c.from, c.n, got, c.want)
		}
	}
}

// deref 讓測試訊息印出指標指向的數字（nil 時印 <nil>）。
func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
