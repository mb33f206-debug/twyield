package main

import "testing"

func TestSolveRequiredRebalances(t *testing.T) {
	pool := []Candidate{
		{Code: "A", Price: 10, lp: 12},
		{Code: "B", Price: 20, lp: 6},
		{Code: "C", Price: 30, lp: 3},
	}
	// B、C 都不到本金的 1%，仍須保留，且兩檔的配息都能減少 A 的投入金額。
	o := PlanOpts{Monthly: 100, Required: map[string]int{"B": 2, "C": 1}}
	_, y := solve(pool, o, 1)
	if len(y) != 3 || !near(y[0]*100, 9972.5) || !near(y[1]*100, 40) || !near(y[2]*100, 30) {
		t.Fatalf("未依兩檔必選股重新配置：%v", y)
	}
	if _, y := solve(pool[:2], o, 1); y != nil {
		t.Fatalf("缺少必選股 C 應無解：%v", y)
	}
}

func TestSolveRequiredSpread(t *testing.T) {
	pool := []Candidate{{Code: "A", Price: 100, lp: 12}, {Code: "B", Price: 10, lp: 6}}
	o := PlanOpts{Monthly: 1, Required: map[string]int{"B": 12}}
	// 必選 B 至少 120 元，且兩檔都不能超過一半，即使已超過收入目標也要各投入 120 元。
	_, y := solve(pool, o, 2)
	if len(y) != 2 || !near(y[0], 120) || !near(y[1], 120) {
		t.Fatalf("必選股的分散限制錯誤：%v", y)
	}
	o.NHI = nhiAvoid
	pool[0].pays = []payment{{subj: nhiThreshold / 2}} // A 最多一股，無法與 B 等額
	if _, y := solve(pool, o, 2); y != nil {
		t.Fatalf("持股上限與分散限制衝突時應無解：%v", y)
	}
}

func TestSolveRequiredEveryMonth(t *testing.T) {
	a := Candidate{Code: "A", Price: 10, lp: 12}
	b := Candidate{Code: "B", Price: 10, lp: 6}
	c := Candidate{Code: "C", Price: 20, lp: 3, pays: []payment{{subj: nhiThreshold / 2}}}
	for m := range 6 {
		a.Share[m], b.Share[m+6], c.Share[m+6] = 1.0/6, 1.0/6, 1.0/6
	}
	pool := []Candidate{a, b, c}
	o := PlanOpts{Monthly: 1, EveryMonth: true, NHI: nhiAvoid, Required: map[string]int{"C": 1}}
	// C 恰好可買一股，只能補足下半年的收入。
	_, y := solve(pool, o, 1)
	if len(y) != 3 || !near(y[0], 50) || !near(y[1], 90) || !near(y[2], 20) {
		t.Fatalf("每月入帳未正確計入必選股：%v", y)
	}
	o.Required["C"] = 2
	if _, y := solve(pool, o, 1); y != nil {
		t.Fatalf("指定股數超過保費上限應無解：%v", y)
	}
}

func TestSolveRequiredAfterPruning(t *testing.T) {
	pool := []Candidate{
		{Code: "A", Price: 10, lp: 12},
		{Code: "B", Price: 0.2, lp: 15, pays: []payment{{subj: nhiThreshold / 2}}},
		{Code: "C", Price: 0.2, lp: 6},
	}
	// B、C 都是零頭，只有 B 可以刪除。重新求解時 C 的位置已改變。
	o := PlanOpts{Monthly: 1, NHI: nhiAvoid, Required: map[string]int{"C": 1}}
	used, y := solve(pool, o, 1)
	if len(y) != 2 || used[1].Code != "C" || !near(y[0], 99.9) || !near(y[1], 0.2) {
		t.Fatalf("刪除零頭後必選股配置錯誤：%v，%v", used, y)
	}
}

// 必選股很大、目標很小時，單形法的係數差到百萬倍：固定的改進門檻會把捨入誤差當成還能改進，
// 選進一欄卻找不到主元而誤判成湊不到（舊版每月 1 元、10 元時算不出來）。
func TestAllocateLargeRequiredSmallTarget(t *testing.T) {
	for _, monthly := range []float64{1, 10, 30, 1000} {
		pool := []Candidate{
			{Code: "A", Price: 500, Est: 2, lp: 2},
			{Code: "B", Price: 10, Est: 3, lp: 3},
			{Code: "C", Price: 10, Est: 4, lp: 4},
		}
		o := PlanOpts{Monthly: monthly, Required: map[string]int{"A": 1000}}
		y := allocatePlan(pool, o, 3)
		if y == nil {
			t.Fatalf("每月 %v 元：應該湊得到", monthly)
		}
		p := roundPortfolio(pool, y, o, 3)
		if len(p.Holdings) != 3 || p.Holdings[0].Shares < 1000 || p.Capital > 1500000*(1+1e-9) {
			t.Fatalf("每月 %v 元：%.0f 元 %+v", monthly, p.Capital, p.Holdings)
		}
	}
}
