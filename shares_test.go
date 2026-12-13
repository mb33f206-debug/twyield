package main

import (
	"math"
	"math/rand"
	"testing"
)

// exactShares 用窮舉（依本金剪枝）找出整數股的最少本金，只適合候選很少、目標很小的情況。
// 規則與 roundPortfolio 相同；找不到比 bound 更少的組合時回傳 -1。
func exactShares(pool []Candidate, o PlanOpts, spread int, bound int64) (int64, []int64) {
	r := newShareRounder(pool, make([]float64, len(pool)), o, spread)
	if r == nil {
		return -1, nil
	}
	best, bestN := bound, []int64(nil)
	n := make([]int64, len(pool))
	got := make([]float64, len(r.got))
	// rest[i][m]：第 i 檔以後全部買到上限時，第 m 月最多還能多領多少，用來剪枝。
	top := make([]int64, len(pool))
	for i := range pool {
		top[i] = min(r.hi[i], bound/(int64(spread)*r.price[i])+1, bound/r.price[i])
	}
	rest := make([][]float64, len(pool)+1)
	rest[len(pool)] = make([]float64, len(got))
	for i := len(pool) - 1; i >= 0; i-- {
		rest[i] = make([]float64, len(got))
		for m := range got {
			rest[i][m] = rest[i+1][m] + max(0, float64(top[i])*r.income[i][m])
		}
	}
	var dfs func(i int, capital int64)
	dfs = func(i int, capital int64) {
		if capital >= best {
			return
		}
		for m, g := range got {
			if g+rest[i][m] < o.Monthly*(1-1e-12) {
				return
			}
		}
		if i == len(pool) {
			held := 0
			for k, x := range n {
				if x > 0 {
					held++
				}
				if !r.fits(k, x, capital) {
					return
				}
			}
			if held >= spread {
				best, bestN = capital, append([]int64(nil), n...)
			}
			return
		}
		for x := r.lo[i]; x <= top[i] && capital+x*r.price[i] < best; x++ {
			n[i] = x
			for m := range got {
				got[m] += float64(x) * r.income[i][m]
			}
			dfs(i+1, capital+x*r.price[i])
			for m := range got {
				got[m] -= float64(x) * r.income[i][m]
			}
		}
		n[i] = 0
	}
	dfs(0, 0)
	if bestN == nil {
		return -1, nil
	}
	return best, bestN
}

// checkRounded 檢查整數股結果：入帳目標、至少 K 檔、少一股後（一股時就是這一股）不超過 1/K、保費上限、必選股數。
func checkRounded(t *testing.T, p portfolio, o PlanOpts, spread int) {
	t.Helper()
	if len(p.Holdings) < spread {
		t.Fatalf("只持有 %d 檔，少於 %d 檔", len(p.Holdings), spread)
	}
	held := make(map[string]int, len(p.Holdings))
	for _, h := range p.Holdings {
		held[h.Code] = h.Shares
		if float64(max(h.Shares-1, 1))*h.Price*float64(spread) > p.Capital+1e-6 {
			t.Fatalf("%s 少一股後仍超過本金的 1/%d：%d 股 × %.2f，本金 %.2f", h.Code, spread, h.Shares, h.Price, p.Capital)
		}
		if h.underCap(o) && h.MaxSubj >= nhiThreshold {
			t.Fatalf("%s 單筆 %.0f 元要扣補充保費", h.Code, h.MaxSubj)
		}
	}
	for code, n := range o.Required {
		if held[code] < n {
			t.Fatalf("必選股 %s 只有 %d 股", code, held[code])
		}
	}
	income := p.Net / 12
	if o.EveryMonth {
		income = math.Inf(1)
		for _, x := range p.ByMonth {
			income = min(income, x)
		}
	}
	if income+1e-7 < o.Monthly {
		t.Fatalf("每月 %.4f 元，未達 %.4f", income, o.Monthly)
	}
}

// 只有 K 檔可選時不能要求每檔金額完全相同：舊做法要買到股價的最小公倍數（約 1.2 兆元）。
func TestRoundPortfolioExactlyKCandidates(t *testing.T) {
	pool := []Candidate{
		{Code: "0056", Price: 45.00, Est: 5.909, lp: 5.849},
		{Code: "0055", Price: 39.11, Est: 3.545, lp: 3.399},
		{Code: "0051", Price: 110.15, Est: 3.178, lp: 3.163},
		{Code: "006201", Price: 29.40, Est: 3.004, lp: 2.943},
		{Code: "0053", Price: 23.40, Est: 2.197, lp: 2.151},
	}
	for i := range pool {
		pool[i].Share[11] = 1
	}
	o := PlanOpts{Monthly: 5000, NHI: nhiDeduct}
	y := allocatePlan(pool, o, 5)
	p := roundPortfolio(pool, y, o, 5)
	checkRounded(t, p, o, 5)
	lp, slack := sum(y)*o.Monthly, 0.0
	for _, c := range pool {
		slack += c.Price
	}
	if p.Capital > lp+slack {
		t.Fatalf("本金 %.0f 元，連續解 %.0f 元，進位最多只該多 %.2f 元", p.Capital, lp, slack)
	}
}

// 分散規則：少一股後不超過 1/K，一股本身也不能超過 1/K，而且至少持有 K 檔。
func TestRoundPortfolioSpreadRule(t *testing.T) {
	// A 每股 100 元、殖利率 12%，B 每股 1 元、殖利率 6%。每月 1 元：連續解各 66.67 元。
	pool := []Candidate{{Code: "A", Price: 100, Est: 12, lp: 12}, {Code: "B", Price: 1, Est: 6, lp: 6}}
	o := PlanOpts{Monthly: 1, NHI: nhiAvoid}
	y := allocatePlan(pool, o, 2)
	p := roundPortfolio(pool, y, o, 2)
	checkRounded(t, p, o, 2)
	// 一股 A 就領到 1 元，但不能只買 1 股 A 加 1 股 B（A 占 99%）：一股 A 不超過一半，本金至少 200 元。
	if !near(p.Capital, 200) || len(p.Holdings) != 2 {
		t.Fatalf("本金 %.2f，預期 200：%+v", p.Capital, p.Holdings)
	}
	// 只用一檔時沒有分散限制。
	y = allocatePlan(pool, o, 1)
	if p := roundPortfolio(pool, y, o, 1); !near(p.Capital, 100) || len(p.Holdings) != 1 {
		t.Fatalf("本金 %.2f，預期 100：%+v", p.Capital, p.Holdings)
	}
}

// randomRoundCase 產生小型隨機題目：monthly 決定每檔大約幾股（1–3 元時每檔只有幾股，最難湊整）。
func randomRoundCase(rng *rand.Rand, trial, maxCands int, monthly, minYield float64) ([]Candidate, PlanOpts, int) {
	n := 2 + rng.Intn(maxCands-1)
	pool := make([]Candidate, n)
	o := PlanOpts{Monthly: monthly, EveryMonth: trial%2 == 1, NHI: nhiDeduct}
	if trial%3 == 0 {
		o.NHI = nhiAvoid
	}
	for i := range pool {
		c := Candidate{Code: string(rune('A' + i)), Price: math.Round((5+rng.Float64()*45)*100) / 100}
		c.Est = minYield + rng.Float64()*(12-minYield)
		c.lp = c.Est
		if o.NHI == nhiAvoid && rng.Intn(2) == 0 {
			subj := nhiThreshold / float64(3+rng.Intn(60)) // 最多可買 2–62 股
			c.pays = []payment{{cash: 1, subj: subj, raw: subj}}
		}
		if o.EveryMonth {
			f := []int{2, 4, 12}[rng.Intn(3)]
			start := rng.Intn(12)
			for k := range f {
				c.Share[(start+k*12/f)%12] += 1 / float64(f)
			}
		} else {
			c.Share[rng.Intn(12)] = 1
		}
		pool[i] = c
	}
	if trial%5 == 0 {
		o.Required = map[string]int{pool[rng.Intn(n)].Code: 1 + rng.Intn(4)}
	}
	return pool, o, 1 + rng.Intn(n)
}

// 連續解可行時，換成整數股一定要成功，而且符合所有條件（每檔只有幾股時最容易出錯）。
// 種子 31、37 會產生剛好 2 萬元的 n 分之一的保費基數：maxShares 和 holding() 的判斷要一致。
func TestRoundPortfolioAlwaysValid(t *testing.T) {
	for _, seed := range []int64{7, 31, 37} {
		rng := rand.New(rand.NewSource(seed))
		for trial := range 2000 {
			pool, o, k := randomRoundCase(rng, trial, 8, float64(1+rng.Intn(3)), 3)
			y := allocatePlan(pool, o, k)
			if y == nil {
				continue
			}
			p := roundPortfolio(pool, y, o, k)
			if len(p.Holdings) == 0 {
				t.Fatalf("種子 %d 第 %d 組：連續解可行，整數股卻失敗", seed, trial)
			}
			checkRounded(t, p, o, k)
		}
	}
}

// 扣保費時 capSmall 會把一部分標的改成壓在 2 萬以下（capped）：整數股也要守住那幾檔的股數上限，其他照常。
func TestRoundPortfolioMixedCaps(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for trial := range 3000 {
		pool, o, k := randomRoundCase(rng, trial, 8, float64(1+rng.Intn(3)), 3)
		if o.NHI != nhiDeduct {
			continue
		}
		for i := range pool {
			if rng.Intn(2) == 0 {
				subj := nhiThreshold / float64(3+rng.Intn(60)) // 最多可買 2–62 股
				pool[i].pays = []payment{{cash: 1, subj: subj, raw: subj}}
				pool[i].capped = true
			}
		}
		y := allocatePlan(pool, o, k)
		if y == nil {
			continue
		}
		p := roundPortfolio(pool, y, o, k)
		if len(p.Holdings) == 0 {
			t.Fatalf("第 %d 組：連續解可行，整數股卻失敗", trial)
		}
		checkRounded(t, p, o, k)
	}
}

// 只有 K 檔可選、其中一檔受補充保費限制只能買 1 股，而且這 1 股超過 1/K：
// 不能拿掉它（就湊不滿 K 檔），要改成加買另一檔，讓它不超過 1/K。
func TestRoundPortfolioCappedExactlyK(t *testing.T) {
	pool := []Candidate{
		{Code: "A", Price: 100, Est: 12, lp: 12, pays: []payment{{cash: 12, subj: 15000, raw: 15000}}},
		{Code: "B", Price: 1, Est: 6, lp: 6},
	}
	for i := range pool {
		pool[i].Share[11] = 1
	}
	o := PlanOpts{Monthly: 1, NHI: nhiAvoid}
	y := allocatePlan(pool, o, 2)
	p := roundPortfolio(pool, y, o, 2)
	checkRounded(t, p, o, 2)
	if !near(p.Capital, 200) || len(p.Holdings) != 2 || p.Holdings[0].Shares != 1 || p.Holdings[1].Shares != 100 {
		t.Fatalf("應買 A 1 股、B 100 股，共 200 元：%.2f %+v", p.Capital, p.Holdings)
	}
}

// 少買股數的搜尋只在連續解用到的標的之間調整，偶爾停在比較貴的組合；
// 舊的嚴格做法（加買到每檔都不超過 1/K）這時比較便宜，要取便宜的那個。
func TestRoundPortfolioStrictTopUpCheaper(t *testing.T) {
	pool := []Candidate{
		{Code: "A", Price: 14.69, Est: 6.734889066682381, lp: 6.734889066682381},
		{Code: "B", Price: 45.94, Est: 11.651430983834565, lp: 11.651430983834565},
		{Code: "C", Price: 20.36, Est: 7.332660935895471, lp: 7.332660935895471},
		{Code: "D", Price: 18.27, Est: 7.054352347704532, lp: 7.054352347704532},
		{Code: "E", Price: 21.08, Est: 11.71552061662116, lp: 11.71552061662116},
	}
	for i, m := range []int{9, 11, 11, 4, 3} {
		pool[i].Share[m] = 1
	}
	o := PlanOpts{Monthly: 1, NHI: nhiDeduct}
	y := allocatePlan(pool, o, 3)
	p := roundPortfolio(pool, y, o, 3)
	checkRounded(t, p, o, 3)
	// 主要的做法得到 A 3、C 2、D 1、E 2 股（145.22 元）；嚴格做法從進位後的 B 1、C 2、E 2 加買 A 1 股。
	// 窮舉的整數最佳解是 131.25 元，兩種做法都沒找到（每檔只有幾股時才會差這麼多）。
	if !near(p.Capital, 143.51) {
		t.Fatalf("本金 %.2f，嚴格做法只要 143.51：%+v", p.Capital, p.Holdings)
	}
	capital := int64(math.Round(p.Capital * priceScale))
	if best, _ := exactShares(pool, o, 3, capital+1); best < 0 || best > capital {
		t.Fatalf("窮舉的整數最佳解 %d，試算 %d", best, capital)
	}
}

// 跟窮舉的整數最佳解比較：結果不低於最佳解，而且絕大多數多出的本金不到最貴標的的一股。
// 少買股數的搜尋只在連續解用到的標的之間調整，每月只領 1–3 元這種每檔只有幾股的題目，偶爾會停在貴二、三成的組合
// （不同種子約 0–1%）。每檔只有幾股或幾十股時才窮舉得完；實際每檔幾百股以上，一股占本金的比例小得多。
func TestRoundPortfolioNearOptimal(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for _, size := range []struct {
		name          string
		cands, trials int
		monthly       func() float64
	}{
		{"每檔幾股", 5, 200, func() float64 { return float64(1 + rng.Intn(3)) }},
		{"每檔幾十股", 3, 150, func() float64 { return float64(5 + rng.Intn(10)) }},
	} {
		solved, exact, within, worst, total := 0, 0, 0, 0.0, 0.0
		for trial := range size.trials {
			pool, o, k := randomRoundCase(rng, trial, size.cands, size.monthly(), 6)
			y := allocatePlan(pool, o, k)
			if y == nil {
				continue
			}
			p := roundPortfolio(pool, y, o, k)
			checkRounded(t, p, o, k)
			capital := int64(math.Round(p.Capital * priceScale))
			best, _ := exactShares(pool, o, k, capital+1)
			var share int64
			for _, c := range pool {
				share = max(share, int64(math.Round(c.Price*priceScale)))
			}
			if best < 0 || best > capital {
				t.Fatalf("%s第 %d 組：窮舉 %d，試算 %d", size.name, trial, best, capital)
			}
			if capital-best < share {
				within++
			}
			solved++
			if best == capital {
				exact++
			}
			gap := float64(capital-best) / float64(best)
			worst, total = max(worst, gap), total+gap
		}
		t.Logf("%s：%d 組中 %d 組等於整數最佳解，%d 組多不到一股，平均多 %.3f%%，最多多 %.3f%%",
			size.name, solved, exact, within, total/float64(solved)*100, worst*100)
		if within < solved*98/100 {
			t.Fatalf("%s：只有 %d / %d 組多不到一股", size.name, within, solved)
		}
	}
}

// 一股就超過 1/K 的才拿掉，而且都跟拿掉前的本金比：Y（400 元）超過 750 元的一半要拿掉，
// X（200 元）沒超過就留著，不能因為 Y 先拿掉、本金變少就跟著拿掉（那樣結果會跟候選順序有關）。
func TestDropSinglesOrderIndependent(t *testing.T) {
	for _, order := range [][]int{{0, 1, 2}, {1, 0, 2}, {2, 1, 0}} {
		price := []int64{400, 200, 1}
		shares := []int64{1, 1, 150}
		r := &shareRounder{price: make([]int64, 3), lo: make([]int64, 3), hi: []int64{9, 9, 999}, n: make([]int64, 3),
			income: [][]float64{{0}, {0}, {0}}, got: make([]float64, 1), spread: 2}
		for k, i := range order {
			r.price[k] = price[i]
		}
		for k, i := range order {
			r.set(k, shares[i])
		}
		r.dropSingles()
		for k, i := range order {
			if want := []int64{0, 1, 150}[i]; r.n[k] != want {
				t.Fatalf("順序 %v：第 %d 檔（%d 元）剩 %d 股，應為 %d", order, k, price[i], r.n[k], want)
			}
		}
	}
}

// 隨機壓力測試裡找到的幾組：只要少了某一步就會變貴或湊不出來。
// 「重試」是第一次修補失敗後改從進位後的股數重新修補，「細倍數」是 scale 每次只放大 2^(1/32) 倍，「換股」是 perturb。
// 除了第一組（整數最佳解是 500 元），預期的本金都是窮舉得到的整數最佳解。
func TestRoundPortfolioHardCases(t *testing.T) {
	months := func(ms ...int) (s [12]float64) {
		for _, m := range ms {
			s[m-1] += 1 / float64(len(ms))
		}
		return
	}
	every := months(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
	// capped 的每次配息在買到 n+1 股時剛好超過 2 萬（避開補充保費時最多買 n 股）。
	capped := func(c Candidate, n int) Candidate {
		subj := nhiThreshold / float64(n+1) * 1.0001
		c.pays = []payment{{cash: 1, subj: subj, raw: subj}}
		return c
	}
	cand := func(code string, price, est float64, share [12]float64) Candidate {
		return Candidate{Code: code, Price: price, Est: est, lp: est, Share: share}
	}
	for _, tc := range []struct {
		name string
		pool []Candidate
		o    PlanOpts
		k    int
		want float64
	}{
		{"沒有重試時要 1000 元", []Candidate{
			capped(cand("A", 250, 9.971, months(3, 6, 9, 12)), 266),
			capped(cand("B", 500, 11.625, every), 187),
			capped(cand("C", 10, 6.033, every), 112),
		}, PlanOpts{Monthly: 1, EveryMonth: true, NHI: nhiAvoid}, 2, 700},
		{"沒有重試時要 500 元", []Candidate{
			cand("A", 40, 3.44, months(6, 12)),
			cand("B", 250, 2.895, every),
			cand("C", 25, 9.129, every),
		}, PlanOpts{Monthly: 1, EveryMonth: true, NHI: nhiDeduct}, 2, 270},
		{"沒有重試或換股時要 2000 元", []Candidate{
			cand("A", 1000, 3.156, every),
			cand("B", 12.5, 11.081, months(1, 4, 7, 10)),
			cand("C", 125, 7.876, every),
		}, PlanOpts{Monthly: 2, EveryMonth: true, NHI: nhiDeduct}, 2, 500},
		{"倍數太粗時湊不出來", []Candidate{
			cand("A", 1000, 8.384, months(10)),
			capped(cand("B", 200, 6.975, months(5)), 282),
			capped(cand("C", 12.5, 5.848, months(8)), 10),
		}, PlanOpts{Monthly: 1, NHI: nhiAvoid}, 3, 3012.5},
		{"倍數太粗時湊不出四檔", []Candidate{
			cand("A", 500, 6.616, months(4)),
			capped(cand("B", 125, 3.059, months(6)), 1),
			cand("C", 25, 9.377, months(9)),
			cand("D", 125, 7.834, months(8)),
		}, PlanOpts{Monthly: 1, NHI: nhiAvoid}, 4, 2000},
		{"沒有換股時要 550 元", []Candidate{
			cand("A", 100, 6.565, months(6)),
			cand("B", 250, 11.195, months(4)),
			cand("C", 200, 7.265, months(10)),
		}, PlanOpts{Monthly: 1, NHI: nhiDeduct}, 2, 400},
	} {
		y := allocatePlan(tc.pool, tc.o, tc.k)
		p := roundPortfolio(tc.pool, y, tc.o, tc.k)
		checkRounded(t, p, tc.o, tc.k)
		if !near(p.Capital, tc.want) {
			t.Errorf("%s：本金 %.2f，應為 %.2f", tc.name, p.Capital, tc.want)
		}
	}
}
