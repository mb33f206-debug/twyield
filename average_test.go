package main

import (
	"math"
	"math/rand"
	"testing"
)

func TestAverageAllocationOrder(t *testing.T) {
	pool := []Candidate{cand(2), cand(8), cand(10), cand(8)}
	for _, caps := range [][]float64{nil, {0, math.Inf(1), 100, 200}} {
		y := allocateAverage(pool, 2, caps)
		if y == nil || y[0] != 0 || !near(y[1], 1200.0/18) || !near(y[2], y[1]) || y[3] != 0 {
			t.Fatalf("同殖利率應優先取原順序較前的標的，配置為 %v", y)
		}
	}
	// 第二檔的上限使本金最多只能投入 160 元，無法各投入 100 元。
	if y := allocateAverage([]Candidate{cand(6), cand(6)}, 2, []float64{math.Inf(1), 80}); y != nil {
		t.Fatalf("應無法同時滿足分散與金額上限，配置為 %v", y)
	}
}

func TestAverageAllocationMatchesLP(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	for trial := 0; trial < 400; trial++ {
		n := 1 + rng.Intn(15)
		k := 1 + rng.Intn(n)
		pool := make([]Candidate, n)
		caps := make([]float64, n)
		for i := range pool {
			pool[i] = cand(float64(rng.Intn(13)))
			caps[i] = rng.Float64() * 160
			switch rng.Intn(5) {
			case 0:
				caps[i] = math.Inf(1)
			case 1:
				caps[i] = 0
			}
		}
		want := allocateLP(pool, false, k, caps)
		got := allocateAverage(pool, k, caps)
		total := sum(got)
		if (got == nil) != (want == nil) || !near(total, sum(want)) {
			t.Fatalf("第 %d 組，本金 %v，單形法 %v", trial, total, sum(want))
		}
		if got == nil {
			continue
		}
		var income float64
		for i, amount := range got {
			if amount < 0 || amount > min(caps[i], total/float64(k))+1e-8 {
				t.Fatalf("第 %d 組，第 %d 檔違反上限：%v", trial, i, amount)
			}
			income += amount * pool[i].lp / 1200
		}
		if !near(income, 1) {
			t.Fatalf("第 %d 組，平均每月收入 %v", trial, income)
		}
	}
}
