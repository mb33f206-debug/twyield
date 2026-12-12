package main

// monthly.go — 存股規劃「每個月都要入帳」的配置（候選超過 32 檔時用）：
// 先用少數標的解線性規劃，再用對偶解把能降低本金的標的加進來，幾輪後仍沒收斂就解完整問題。

// allocateMonthly 先解少數標的，再用對偶解檢查其餘標的能否降低本金。
// 如果全部都滿足對偶限制，這組金額也就是整個候選池的線性規劃最佳解。
func allocateMonthly(pool []Candidate, spread int, caps []float64) []float64 {
	selected := make([]bool, len(pool))
	for _, i := range yieldOrder(pool)[:spread] {
		selected[i] = true
	}
	// 每月先納入當月收入率最高的一檔，避免漏掉特定月份。
	for month := range 12 {
		best := -1
		var rate float64
		for i := range pool {
			if caps != nil && caps[i] == 0 {
				continue
			}
			if r := pool[i].lp * pool[i].Share[month]; r > rate {
				best, rate = i, r
			}
		}
		if best < 0 {
			return nil
		}
		selected[best] = true
	}

	// 子問題無解、或連續幾輪仍須增加標的時，直接解完整問題。
	subset := make([]Candidate, 0, min(len(pool), 48))
	var limits []float64
	for range 6 {
		subset = subset[:0]
		limits = limits[:0]
		for i, take := range selected {
			if take {
				subset = append(subset, pool[i])
				if caps != nil {
					limits = append(limits, caps[i])
				}
			}
		}
		amounts, prices, spreadCost := solveDual(subset, true, spread, limits)
		if amounts == nil {
			break
		}
		// 未入選標的的個別上限、分散限制對偶變數都設為零。
		// 計算 Σ_m 收入率·λ_m + Σ_j ν_j/spread，超過 1 就加入下一輪。
		added := false
		for i, take := range selected {
			if take {
				continue
			}
			value := spreadCost
			for m, price := range prices {
				value += pool[i].lp / 100 * pool[i].Share[m] * price
			}
			if value > 1+1e-10 {
				selected[i] = true
				added = true
			}
		}
		if !added {
			result := make([]float64, len(pool))
			j := 0
			for i, take := range selected {
				if take {
					result[i] = amounts[j]
					j++
				}
			}
			return result
		}
	}
	return allocateLP(pool, true, spread, caps)
}
