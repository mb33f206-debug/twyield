package main

// solver_test.go — 用精確分數（big.Rat）的兩階段原問題單形法，檢查 solveDual 與 allocate 的浮點解。
// 原問題：最小化 Σx，每月收入 ≥ 1、每檔 ≤ Σx/K、上限 x_j ≤ cap_j、下限 x_j ≥ floor_j、x ≥ 0。

import (
	"fmt"
	"math"
	"math/big"
	"math/rand"
	"testing"
)

// exactLP 解「最小化 c·x，A x = b，x ≥ 0」（b ≥ 0），回傳最佳值；不可行時 ok 為 false。
func exactLP(A [][]*big.Rat, b, c []*big.Rat) (*big.Rat, bool) {
	m, n := len(A), len(c)
	width := n + m + 1 // 原變數、人工變數、右手邊
	T := make([][]*big.Rat, m)
	basis := make([]int, m)
	for i := range T {
		T[i] = make([]*big.Rat, width)
		for j := range T[i] {
			T[i][j] = new(big.Rat)
		}
		for j := 0; j < n; j++ {
			T[i][j].Set(A[i][j])
		}
		T[i][n+i].SetInt64(1)
		T[i][width-1].Set(b[i])
		basis[i] = n + i
	}
	pivot := func(r, col int) {
		pv := new(big.Rat).Set(T[r][col])
		for j := range T[r] {
			T[r][j].Quo(T[r][j], pv)
		}
		for i := range T {
			if i == r || T[i][col].Sign() == 0 {
				continue
			}
			f := new(big.Rat).Set(T[i][col])
			for j := range T[i] {
				T[i][j].Sub(T[i][j], new(big.Rat).Mul(f, T[r][j]))
			}
		}
		basis[r] = col
	}
	// run 以 Bland 規則最小化 cost·x（只考慮 allowed 的欄位），回傳 false 表示無界。
	run := func(cost []*big.Rat, allowed func(int) bool) bool {
		for {
			col := -1
			for j := 0; j < width-1 && col < 0; j++ {
				if !allowed(j) {
					continue
				}
				// 檢驗數 = cost_j − Σ cost_basis · T[i][j]
				d := new(big.Rat).Set(cost[j])
				for i := range T {
					d.Sub(d, new(big.Rat).Mul(cost[basis[i]], T[i][j]))
				}
				if d.Sign() < 0 {
					col = j
				}
			}
			if col < 0 {
				return true
			}
			row := -1
			var best *big.Rat
			for i := range T {
				if T[i][col].Sign() <= 0 {
					continue
				}
				r := new(big.Rat).Quo(T[i][width-1], T[i][col])
				if row < 0 || r.Cmp(best) < 0 || r.Cmp(best) == 0 && basis[i] < basis[row] {
					row, best = i, r
				}
			}
			if row < 0 {
				return false
			}
			pivot(row, col)
		}
	}
	zero := new(big.Rat)
	cost1 := make([]*big.Rat, width-1)
	for j := range cost1 {
		cost1[j] = new(big.Rat)
		if j >= n {
			cost1[j].SetInt64(1)
		}
	}
	run(cost1, func(int) bool { return true })
	phase1 := new(big.Rat)
	for i := range T {
		if basis[i] >= n {
			phase1.Add(phase1, T[i][width-1])
		}
	}
	if phase1.Cmp(zero) > 0 {
		return nil, false
	}
	// 把留在基底、值為 0 的人工變數換出去；換不出去的列是多餘的，留著也不影響。
	for i := range T {
		if basis[i] < n {
			continue
		}
		for j := 0; j < n; j++ {
			if T[i][j].Sign() != 0 {
				pivot(i, j)
				break
			}
		}
	}
	cost2 := make([]*big.Rat, width-1)
	for j := range cost2 {
		cost2[j] = new(big.Rat)
		if j < n {
			cost2[j].Set(c[j])
		} else {
			cost2[j].SetInt64(1 << 40) // 多餘列的人工變數不能再變大
		}
	}
	if !run(cost2, func(j int) bool { return j < n }) {
		return nil, true // 這裡的問題有下界，不會發生
	}
	obj := new(big.Rat)
	for i := range T {
		if basis[i] < n {
			obj.Add(obj, new(big.Rat).Mul(c[basis[i]], T[i][width-1]))
		}
	}
	return obj, true
}

type exactCase struct {
	rate   [][]*big.Rat // rate[j][m]：第 j 檔每投入 1 元在第 m 個月的收入
	spread int
	caps   []*big.Rat // nil 表示不限
	floors []*big.Rat // nil 表示沒有下限
}

// solveExact 把原問題換成標準式後用 exactLP 求解。
func solveExact(ec exactCase) (*big.Rat, bool) {
	n := len(ec.rate)
	months := len(ec.rate[0])
	type row struct {
		coef []*big.Rat
		rhs  *big.Rat
		le   bool // true：≤；false：≥
	}
	var rows []row
	newRow := func() []*big.Rat {
		r := make([]*big.Rat, n)
		for j := range r {
			r[j] = new(big.Rat)
		}
		return r
	}
	for m := 0; m < months; m++ {
		r := newRow()
		for j := 0; j < n; j++ {
			r[j].Set(ec.rate[j][m])
		}
		rows = append(rows, row{r, big.NewRat(1, 1), false})
	}
	if ec.spread > 1 {
		inv := big.NewRat(1, int64(ec.spread))
		for j := 0; j < n; j++ {
			r := newRow()
			for i := 0; i < n; i++ {
				r[i].Neg(inv)
			}
			r[j].Add(r[j], big.NewRat(1, 1))
			rows = append(rows, row{r, new(big.Rat), true})
		}
	}
	for j := 0; j < n; j++ {
		if ec.caps[j] != nil {
			r := newRow()
			r[j].SetInt64(1)
			rows = append(rows, row{r, ec.caps[j], true})
		}
		if ec.floors[j] != nil {
			r := newRow()
			r[j].SetInt64(1)
			rows = append(rows, row{r, ec.floors[j], false})
		}
	}
	// 每一列加一個鬆弛（≤）或剩餘（≥）變數，右手邊是負的就整列乘 −1。
	total := n + len(rows)
	A := make([][]*big.Rat, len(rows))
	b := make([]*big.Rat, len(rows))
	for i, r := range rows {
		A[i] = make([]*big.Rat, total)
		for j := range A[i] {
			A[i][j] = new(big.Rat)
		}
		for j := 0; j < n; j++ {
			A[i][j].Set(r.coef[j])
		}
		if r.le {
			A[i][n+i].SetInt64(1)
		} else {
			A[i][n+i].SetInt64(-1)
		}
		b[i] = new(big.Rat).Set(r.rhs)
		if b[i].Sign() < 0 {
			for j := range A[i] {
				A[i][j].Neg(A[i][j])
			}
			b[i].Neg(b[i])
		}
	}
	c := make([]*big.Rat, total)
	for j := range c {
		c[j] = new(big.Rat)
		if j < n {
			c[j].SetInt64(1)
		}
	}
	return exactLP(A, b, c)
}

func ratF(r *big.Rat) float64 { f, _ := r.Float64(); return f }

// randomExactCase 隨機產生一組刁鑽的資料：殖利率差很多、上限可能極小或為 0、下限、重複的標的、只在少數月份入帳。
func randomExactCase(rng *rand.Rand, everyMonth bool) (exactCase, []Candidate, []float64, []holdingFloor) {
	n := 1 + rng.Intn(7)
	ec := exactCase{spread: 1 + rng.Intn(n), caps: make([]*big.Rat, n), floors: make([]*big.Rat, n)}
	cands := make([]Candidate, n)
	var caps []float64
	var floors []holdingFloor
	withCaps := rng.Intn(2) == 0
	if withCaps {
		caps = make([]float64, n)
	}
	for j := 0; j < n; j++ {
		if j > 0 && rng.Intn(6) == 0 {
			cands[j] = cands[j-1] // 完全相同的兩檔：退化
		} else {
			// 殖利率 0.01%–20%，以分數表示（lp 是百分比）；偶爾是負的（配股多、扣掉補充保費後變負，真實資料有）
			cands[j].lp = float64(1+rng.Intn(2000)) / 100
			if rng.Intn(10) == 0 {
				cands[j].lp = -float64(1+rng.Intn(50)) / 100
			}
			if everyMonth {
				w := make([]int, 12)
				total := 0
				for k := 0; k < 1+rng.Intn(4); k++ {
					m := rng.Intn(12)
					w[m] += 1 + rng.Intn(5)
					total += w[m]
				}
				for m := range w {
					cands[j].Share[m] = float64(w[m]) / float64(total)
				}
			}
		}
		rates := make([]*big.Rat, 1)
		lp := new(big.Rat).SetFloat64(cands[j].lp)
		lp.Quo(lp, big.NewRat(100, 1))
		if everyMonth {
			rates = make([]*big.Rat, 12)
			for m := range rates {
				rates[m] = new(big.Rat).Mul(lp, new(big.Rat).SetFloat64(cands[j].Share[m]))
			}
		} else {
			rates[0] = new(big.Rat).Quo(lp, big.NewRat(12, 1))
		}
		ec.rate = append(ec.rate, rates)
		if withCaps {
			caps[j] = math.Inf(1)
			switch rng.Intn(8) {
			case 0:
				caps[j] = 0
			case 1, 2:
				// 0.001 到 10000：每月目標很大時上限可以極小
				caps[j] = math.Pow(10, -3+7*rng.Float64())
			}
			if !math.IsInf(caps[j], 1) {
				ec.caps[j] = new(big.Rat).SetFloat64(caps[j])
			}
		}
		if rng.Intn(5) == 0 {
			f := math.Pow(10, -3+6*rng.Float64())
			floors = append(floors, holdingFloor{j, f})
			ec.floors[j] = new(big.Rat).SetFloat64(f)
		}
	}
	return ec, cands, caps, floors
}

func TestSolveDualMatchesExactLP(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	infeasible, solved := 0, 0
	for trial := 0; trial < 800; trial++ {
		everyMonth := trial%2 == 0
		ec, cands, caps, floors := randomExactCase(rng, everyMonth)
		want, ok := solveExact(ec)
		got, _, _ := solveDual(cands, everyMonth, ec.spread, caps, floors...)
		if !ok {
			infeasible++
			if got != nil {
				t.Fatalf("第 %d 組應無解，solveDual 給出 %v", trial, got)
			}
			if y := allocate(cands, everyMonth, ec.spread, caps, floors...); y != nil {
				t.Fatalf("第 %d 組應無解，allocate 給出 %v", trial, y)
			}
			continue
		}
		solved++
		if got == nil {
			t.Fatalf("第 %d 組有解 %v，solveDual 回傳無解（n=%d K=%d caps=%v floors=%v）", trial, ratF(want), len(cands), ec.spread, caps, floors)
		}
		w, total := ratF(want), sum(got)
		if math.Abs(total-w) > 1e-7*math.Max(1, w) {
			t.Fatalf("第 %d 組本金 %v，精確解 %v（n=%d K=%d caps=%v floors=%v）", trial, total, w, len(cands), ec.spread, caps, floors)
		}
		checkFeasible(t, trial, cands, everyMonth, ec.spread, caps, floors, got)
		// 正式流程（allocate：全年平均的快速算法或欄生成）也要得到同樣的本金
		y := allocate(cands, everyMonth, ec.spread, caps, floors...)
		if y == nil || math.Abs(sum(y)-w) > 1e-7*math.Max(1, w) {
			t.Fatalf("第 %d 組 allocate 本金 %v，精確解 %v", trial, sum(y), w)
		}
		checkFeasible(t, trial, cands, everyMonth, ec.spread, caps, floors, y)
	}
	t.Logf("有解 %d 組、無解 %d 組", solved, infeasible)
}

func checkFeasible(t *testing.T, trial int, cands []Candidate, everyMonth bool, spread int, caps []float64, floors []holdingFloor, y []float64) {
	t.Helper()
	if why := infeasibility(cands, everyMonth, spread, caps, floors, y); why != "" {
		t.Fatalf("第 %d 組%s", trial, why)
	}
}

// infeasibility 說明金額違反哪一條限制，都符合時回傳空字串（容許誤差跟 lpFeasible 相同等級）。
func infeasibility(cands []Candidate, everyMonth bool, spread int, caps []float64, floors []holdingFloor, y []float64) string {
	total := sum(y)
	tol := 1e-7 * math.Max(1, total)
	var income [12]float64
	for j, c := range cands {
		if y[j] < -tol || y[j] > total/float64(spread)+tol || caps != nil && y[j] > caps[j]+tol {
			return fmt.Sprintf("第 %d 檔金額 %v 違反上限（總額 %v，K=%d）", j, y[j], total, spread)
		}
		for m := range income {
			if everyMonth {
				income[m] += y[j] * c.lp / 100 * c.Share[m]
			} else {
				income[m] += y[j] * c.lp / 1200
			}
		}
	}
	for _, f := range floors {
		if y[f.index] < f.amount-tol {
			return fmt.Sprintf("第 %d 檔金額 %v 低於下限 %v", f.index, y[f.index], f.amount)
		}
	}
	for m, v := range income {
		if v < 1-1e-7 {
			return fmt.Sprintf("第 %d 月收入 %v 不到 1", m+1, v)
		}
	}
	return ""
}

// 真實資料：20 檔 ETF、每個月都要入帳、K = 20（分散限制的對偶欄完全相依，最容易退化）。
// 主元門檻太小時，某些排列順序會拿捨入誤差當主元，算出比最佳解貴、又違反 1/K 的配置。
var degenerateETFs = []struct {
	lp    float64
	share [12]float64
}{
	{6.54744398274309, [12]float64{0, 0, 0.12574850299401197, 0, 0, 0.1976047904191617, 0, 0, 0.3023952095808383, 0, 0, 0.37425149700598803}},
	{6.3972172588832485, [12]float64{0.2047244094488189, 0, 0, 0.2047244094488189, 0, 0, 0.26246719160104987, 0, 0, 0.32808398950131235, 0, 0}},
	{6.391862955032121, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{5.551246179887617, [12]float64{0.23664122137404578, 0, 0, 0.22900763358778625, 0, 0, 0.23664122137404578, 0, 0, 0.29770992366412213, 0, 0}},
	{5.119069852892586, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{4.498448992964491, [12]float64{0.24358974358974358, 0, 0, 0.24358974358974358, 0, 0, 0.24358974358974358, 0, 0, 0.2692307692307692, 0, 0}},
	{4.4377008298049585, [12]float64{0, 0, 0.25, 0, 0, 0.25, 0, 0, 0.25, 0, 0, 0.25}},
	{4.405995575823963, [12]float64{0, 0.10596301682942033, 0, 0, 0.21815915229586538, 0, 0, 0.36422189902347807, 0, 0, 0.31165593185123625, 0}},
	{4.408936868103762, [12]float64{0, 0, 0, 0.24583333333333332, 0, 0.24583333333333332, 0, 0, 0.25, 0, 0, 0.25833333333333336}},
	{4.191771614303887, [12]float64{0, 0, 0, 0.25, 0, 0.24206349206349206, 0, 0, 0.25, 0, 0, 0.25793650793650796}},
	{4.079184901727203, [12]float64{0, 0.25, 0, 0, 0.25, 0, 0, 0.25, 0, 0, 0.25, 0}},
	{4.029146945885388, [12]float64{0, 0.24180327868852458, 0, 0, 0.2459016393442623, 0, 0, 0.2459016393442623, 0, 0, 0.26639344262295084, 0}},
	{3.339746704574826, [12]float64{0, 0.25, 0, 0, 0.25, 0, 0, 0.25, 0, 0, 0.25, 0}},
	{3.3810049387213037, [12]float64{0, 0, 0, 0, 0, 0, 0, 0.3652019002375297, 0, 0, 0, 0.6347980997624703}},
	{3.277568408113275, [12]float64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}},
	{2.2282608695652173, [12]float64{0, 0.25, 0, 0, 0.25, 0, 0, 0.25, 0, 0, 0.25, 0}},
	{1.9114244558258642, [12]float64{0, 0.5901639344262296, 0, 0, 0, 0, 0, 0.4098360655737705, 0, 0, 0, 0}},
	{1.8455674985490422, [12]float64{0, 0.625, 0, 0, 0, 0, 0, 0.37499999999999994, 0, 0, 0, 0}},
	{1.6607456196829897, [12]float64{0, 0.5454545454545454, 0, 0, 0, 0, 0, 0.45454545454545453, 0, 0, 0, 0}},
	{1.5723920973777215, [12]float64{0, 0.21998320738874894, 0, 0, 0.21998320738874894, 0, 0, 0.2846347607052897, 0, 0, 0.2753988245172124, 0}},
}

func TestSolveDualDegenerateRealPool(t *testing.T) {
	cands := make([]Candidate, len(degenerateETFs))
	ec := exactCase{spread: len(cands), caps: make([]*big.Rat, len(cands)), floors: make([]*big.Rat, len(cands))}
	for i, f := range degenerateETFs {
		cands[i] = Candidate{lp: f.lp, Share: f.share}
		lp := new(big.Rat).Quo(new(big.Rat).SetFloat64(f.lp), big.NewRat(100, 1))
		rates := make([]*big.Rat, 12)
		for m := range rates {
			rates[m] = new(big.Rat).Mul(lp, new(big.Rat).SetFloat64(f.share[m]))
		}
		ec.rate = append(ec.rate, rates)
	}
	want, ok := solveExact(ec)
	if !ok {
		t.Fatal("精確解應該有解")
	}
	w := ratF(want)
	rng := rand.New(rand.NewSource(1))
	perm := make([]Candidate, len(cands))
	for trial := range 50 {
		copy(perm, cands)
		if trial > 0 {
			for i, j := range rng.Perm(len(cands)) {
				perm[i] = cands[j]
			}
		}
		y, _, _ := solveDual(perm, true, len(perm), nil)
		if y == nil || math.Abs(sum(y)-w) > 1e-7*w {
			t.Fatalf("第 %d 種排列本金 %v，精確解 %v", trial, sum(y), w)
		}
		checkFeasible(t, trial, perm, true, len(perm), nil, nil, y)
	}
}

// 有必選股（最低投入）和個別上限時，欄生成的結果要跟一次解整個候選池相同。
func TestColumnGenerationMatchesDenseLP(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for trial := range 120 {
		pool := make([]Candidate, 20+rng.Intn(50))
		k := 1 + rng.Intn(12)
		every := trial%3 != 0
		var caps []float64
		if trial%2 == 0 {
			caps = make([]float64, len(pool))
		}
		for i := range pool {
			c := cand(0.5 + rng.Float64()*9)
			freq := []int{1, 2, 4, 12}[rng.Intn(4)]
			start := rng.Intn(12)
			for j := range freq {
				c.Share[(start+j*12/freq)%12] = 1 / float64(freq)
			}
			pool[i] = c
			if caps != nil {
				caps[i] = rng.Float64() * 80
				if rng.Intn(6) == 0 {
					caps[i] = math.Inf(1)
				}
			}
		}
		var floors []holdingFloor
		for _, j := range rng.Perm(len(pool))[:1+rng.Intn(3)] {
			amount := rng.Float64() * 30
			if caps != nil {
				amount = min(amount, caps[j])
			}
			floors = append(floors, holdingFloor{j, amount})
		}
		got := allocateLP(pool, every, k, caps, floors...)
		want, _, _ := solveDual(pool, every, k, caps, floors...)
		if (got == nil) != (want == nil) || !near(sum(got), sum(want)) {
			t.Fatalf("第 %d 組 n=%d k=%d every=%v caps=%v，欄生成本金 %v，完整問題本金 %v", trial, len(pool), k, every, caps != nil, sum(got), sum(want))
		}
		if got != nil {
			checkFeasible(t, trial, pool, every, k, caps, floors, got)
		}
	}
}

// realisticPool 產生配息型態像真實資料的候選池：月配、季配（金額略有差異）、年配、半年配。
func realisticPool(rng *rand.Rand, n int) []Candidate {
	cands := make([]Candidate, n)
	for j := range cands {
		c := Candidate{Code: fmt.Sprint(j)}
		c.lp = 2 + rng.Float64()*8
		switch r := rng.Intn(10); {
		case r < 3:
			for m := range c.Share {
				c.Share[m] = 1.0 / 12
			}
		case r < 6:
			s := rng.Intn(3)
			w := [4]float64{}
			tot := 0.0
			for k := range w {
				w[k] = 1 + 0.3*rng.Float64()
				tot += w[k]
			}
			for k := range w {
				c.Share[s+3*k] = w[k] / tot
			}
		case r < 8:
			c.Share[5+rng.Intn(5)] = 1
		default:
			s := rng.Intn(6)
			a := 0.3 + 0.4*rng.Float64()
			c.Share[s], c.Share[s+6] = a, 1-a
		}
		cands[j] = c
	}
	return cands
}

// 20～250 檔、K 最多 30、必選股下限和個別上限都有的隨機候選池：算出的配置都要真的符合限制，
// 回傳湊不到時，整個候選池也要真的湊不到。退化主元的右手邊變成微小負數時，
// 舊版在這裡會把可行的判成湊不到（第 1018 組），或算出超過 1/K 的配置（第 1840 組）。
func TestAllocateRealisticPools(t *testing.T) {
	rng := rand.New(rand.NewSource(20261213))
	for trial := range 2000 {
		n := 20 + rng.Intn(230)
		cands := realisticPool(rng, n)
		every := rng.Intn(5) != 0
		var caps []float64
		if rng.Intn(2) == 0 {
			caps = make([]float64, n)
			for j := range caps {
				caps[j] = 3 + rng.Float64()*60
				if rng.Intn(10) == 0 {
					caps[j] = math.Inf(1)
				}
			}
		}
		var floors []holdingFloor
		nf := rng.Intn(4)
		if !every && nf == 0 {
			nf = 1
		}
		for _, j := range rng.Perm(n)[:nf] {
			amount := math.Pow(10, -1+2.5*rng.Float64())
			if caps != nil && amount > caps[j] {
				amount = caps[j] * rng.Float64()
			}
			floors = append(floors, holdingFloor{j, amount})
		}
		k := 1 + rng.Intn(min(n, 30))
		y := allocate(cands, every, k, caps, floors...)
		if y != nil {
			checkFeasible(t, trial, cands, every, k, caps, floors, y)
			continue
		}
		if full, _, _ := solveDual(cands, every, k, caps, floors...); full != nil && infeasibility(cands, every, k, caps, floors, full) == "" {
			t.Fatalf("第 %d 組（n=%d K=%d）回報湊不到，但整個候選池的解 %v 符合限制", trial, n, k, sum(full))
		}
	}
}

// 每個月都要入帳、K = 28、一檔必選股的 43 檔候選池（隨機產生）：舊版拿 1e-9 大小的主元配上微小負數的右手邊，
// 算出比最佳解便宜 1.1%、有 26 檔超過 1/K 的「最佳解」，再拿去換整數股會跑好幾分鐘。
var degenerateFloorPool = []struct {
	lp    float64
	share [12]float64
}{
	{9.30806759730859, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{7.973706129015184, [12]float64{0, 0.2544194396521534, 0, 0, 0.22947626116732778, 0, 0, 0.2393874773915008, 0, 0, 0.276716821789018, 0}},
	{6.584909059221974, [12]float64{0, 0.2123186458023564, 0, 0, 0.2639869962165689, 0, 0, 0.26313001746249226, 0, 0, 0.26056434051858257, 0}},
	{3.684428145565282, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{7.477687349491377, [12]float64{0.23883583176362747, 0, 0, 0.23290058637967836, 0, 0, 0.2714462931651763, 0, 0, 0.2568172886915179, 0, 0}},
	{7.61850826155958, [12]float64{0.49801230902689875, 0, 0, 0, 0, 0, 0.5019876909731013, 0, 0, 0, 0, 0}},
	{6.179036102971001, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{7.778541850379607, [12]float64{0, 0, 0.22740376935910928, 0, 0, 0.2686971097304086, 0, 0, 0.26853638329542684, 0, 0, 0.23536273761505525}},
	{7.623536277972836, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{2.553398353515635, [12]float64{0, 0, 0.47748485246576766, 0, 0, 0, 0, 0, 0.5225151475342323, 0, 0, 0}},
	{9.417234722068558, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{3.97534166491402, [12]float64{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}},
	{8.479964551568404, [12]float64{0, 0.24645098771782217, 0, 0, 0.25076988171830833, 0, 0, 0.2387451812596069, 0, 0, 0.2640339493042626, 0}},
	{3.705907902644758, [12]float64{0.2500676740894752, 0, 0, 0.26787491528712687, 0, 0, 0.23709005119398943, 0, 0, 0.24496735942940848, 0, 0}},
	{4.969167252436847, [12]float64{0, 0.5668820114817752, 0, 0, 0, 0, 0, 0.4331179885182248, 0, 0, 0, 0}},
	{4.6796487848106025, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{6.464338543096052, [12]float64{0, 0, 0, 0, 0.6135344756405439, 0, 0, 0, 0, 0, 0.38646552435945614, 0}},
	{8.955433780398948, [12]float64{0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0}},
	{4.889494585314107, [12]float64{0, 0, 0, 0, 0.6882069236904231, 0, 0, 0, 0, 0, 0.31179307630957687, 0}},
	{5.176081785608851, [12]float64{0, 0, 0.24330166344677479, 0, 0, 0.24582518783289192, 0, 0, 0.23678206541228466, 0, 0, 0.27409108330804866}},
	{6.19946020806054, [12]float64{0, 0.5760560554554616, 0, 0, 0, 0, 0, 0.42394394454453843, 0, 0, 0, 0}},
	{6.8580011642122445, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{3.1166920839657806, [12]float64{0, 0, 0.26212455756160996, 0, 0, 0.24088152610261898, 0, 0, 0.24282949401213338, 0, 0, 0.25416442232363756}},
	{5.115079015173984, [12]float64{0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0}},
	{6.804728414037211, [12]float64{0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0}},
	{3.909371203577929, [12]float64{0.24852792382538091, 0, 0, 0.25309350224288313, 0, 0, 0.24063348035040308, 0, 0, 0.2577450935813329, 0, 0}},
	{9.895969976460385, [12]float64{0, 0.24994162137742745, 0, 0, 0.2631878817585343, 0, 0, 0.2569907717150343, 0, 0, 0.22987972514900398, 0}},
	{3.8992906145313606, [12]float64{0, 0, 0.21473729233996025, 0, 0, 0.27307020380538527, 0, 0, 0.2708142502134844, 0, 0, 0.2413782536411701}},
	{9.149599786734878, [12]float64{0, 0, 0.6467731915567372, 0, 0, 0, 0, 0, 0.3532268084432628, 0, 0, 0}},
	{9.801190644954099, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{2.368157677084694, [12]float64{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}},
	{9.156832905416064, [12]float64{0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0}},
	{2.6904469810433405, [12]float64{0.23776052572860817, 0, 0, 0.249376657339383, 0, 0, 0.2488894451272851, 0, 0, 0.2639733718047237, 0, 0}},
	{2.6428421978296113, [12]float64{0.2434147283224622, 0, 0, 0.23786471558482766, 0, 0, 0.25801674068982466, 0, 0, 0.26070381540288545, 0, 0}},
	{4.982356143274765, [12]float64{0.5939815352766045, 0, 0, 0, 0, 0, 0.40601846472339553, 0, 0, 0, 0, 0}},
	{7.371027721608981, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{3.046214079827986, [12]float64{0, 0, 0.2396852375411382, 0, 0, 0.23287096961061834, 0, 0, 0.26713433652258556, 0, 0, 0.2603094563256577}},
	{2.8945588246412974, [12]float64{0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0}},
	{5.817422072321939, [12]float64{0, 0.25235254221538816, 0, 0, 0.24979409519922804, 0, 0, 0.25000108980462415, 0, 0, 0.2478522727807596, 0}},
	{9.973283481955022, [12]float64{0, 0, 0, 0, 0.40550792642666217, 0, 0, 0, 0, 0, 0.5944920735733379, 0}},
	{7.260967951015467, [12]float64{0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0}},
	{6.178940477112323, [12]float64{0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333, 0.08333333333333333}},
	{5.348659807515476, [12]float64{0, 0.2693900689688019, 0, 0, 0.23925930283454974, 0, 0, 0.26784811397187885, 0, 0, 0.2235025142247696, 0}},
}

func TestAllocateDegenerateWithFloor(t *testing.T) {
	cands := make([]Candidate, len(degenerateFloorPool))
	for i, c := range degenerateFloorPool {
		cands[i] = Candidate{lp: c.lp, Share: c.share}
	}
	const k, exact = 28, 255.7455941602213 // solveExact 算出的最佳解（約 2.5 秒，不在測試裡重算）
	floors := []holdingFloor{{0, 5.96086680832082}}
	y := allocate(cands, true, k, nil, floors...)
	if y == nil || math.Abs(sum(y)-exact) > 1e-7*exact {
		t.Fatalf("本金 %v，精確解 %v", sum(y), exact)
	}
	checkFeasible(t, 0, cands, true, k, nil, floors, y)
}
