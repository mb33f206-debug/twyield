package main

// monthly.go — 存股規劃的線性規劃配置（每個月都要入帳、有必選股，或全年平均的快速算法放棄時用）：
// 先解少數標的，再用對偶解把能降低本金的標的加進來（欄生成），直到其餘標的都無法再降低本金。

import "slices"

// allocateLP 找出本金最少的配法，結果和一次解整個候選池的線性規劃相同。
// 子問題湊不到時，單形法回傳的無界方向指出缺哪一種收入，把能補上的標的加進來再解；沒有標的能補就是整個候選池都湊不到。
// 每一輪至少加進一檔（或改成倒序重來一次），所以一定會停。
func allocateLP(pool []Candidate, everyMonth bool, spread int, caps []float64, floors ...holdingFloor) []float64 {
	if spread < 1 || spread > len(pool) {
		return nil
	}
	selected := make([]bool, len(pool))
	for _, i := range yieldOrder(pool)[:spread] {
		selected[i] = true
	}
	for _, f := range floors {
		selected[f.index] = true
	}
	// 每月先納入當月收入率最高的一檔，避免漏掉特定月份。
	for m := range periods(everyMonth) {
		best, bestRate := -1, 0.0
		for i := range pool {
			if caps != nil && caps[i] == 0 {
				continue
			}
			if r := pool[i].monthRate(m, everyMonth); r > bestRate {
				best, bestRate = i, r
			}
		}
		if best < 0 {
			return nil // 這個月沒有任何標的入帳
		}
		selected[best] = true
	}

	var subset []Candidate
	var limits []float64
	var index []int // 子問題第幾檔對應到 pool 的第幾檔
	sub := make([]holdingFloor, len(floors))
	// 退化的題目（例如 K 等於檔數）偶爾被浮點誤差帶偏：解出來不可行，或誤判湊不到。
	// 這時把子問題的標的倒過來排再做一次：Bland 規則依順序選主元，會走另一條路。
	reverse := false
	for {
		subset, limits, index = subset[:0], limits[:0], index[:0]
		for i := range pool {
			if reverse {
				i = len(pool) - 1 - i
			}
			if selected[i] {
				subset = append(subset, pool[i])
				index = append(index, i)
				if caps != nil {
					limits = append(limits, caps[i])
				}
			}
		}
		for k, f := range floors {
			sub[k] = holdingFloor{slices.Index(index, f.index), f.amount}
		}
		amounts, prices, spreadCost := solveDual(subset, everyMonth, spread, limits, sub...)
		if prices == nil {
			return nil // 單形法沒有收斂
		}
		// 沒入選的標的，個別上限和分散限制的對偶變數都是零：Σ_m 收入率·λ_m + Σ_j ν_j/spread 超過 1 就能降低本金。
		// 子問題湊不到時 λ、ν 是無界方向，大於 0 就表示這一檔能補上缺的收入。
		threshold := 1.0
		if amounts == nil {
			threshold = 0
		}
		added := false
		for i := range pool {
			if selected[i] {
				continue
			}
			value := spreadCost
			for m, price := range prices {
				value += pool[i].monthRate(m, everyMonth) * price
			}
			if value > threshold+1e-10 {
				selected[i] = true
				added = true
			}
		}
		if added {
			continue
		}
		if amounts == nil && !reverse {
			reverse = true
			continue
		}
		if amounts == nil {
			return nil
		}
		result := make([]float64, len(pool))
		for j, i := range index {
			result[i] = amounts[j]
		}
		if !lpFeasible(pool, everyMonth, spread, caps, floors, result) {
			if reverse {
				return nil // 倒序也不行就當作沒收斂
			}
			reverse = true
			continue
		}
		return result
	}
}

// lpFeasible 檢查金額是否真的滿足每月收入、1/K、個別上限和必選下限（容許極小的浮點誤差）。
func lpFeasible(pool []Candidate, everyMonth bool, spread int, caps []float64, floors []holdingFloor, y []float64) bool {
	const tol = 1e-7
	total := sum(y)
	for j, v := range y {
		if v < -tol*total || v > total/float64(spread)*(1+tol) || caps != nil && v > caps[j]*(1+tol) {
			return false
		}
	}
	for _, f := range floors {
		if y[f.index] < f.amount*(1-tol) {
			return false
		}
	}
	for m := range periods(everyMonth) {
		income := 0.0
		for j, v := range y {
			income += v * pool[j].monthRate(m, everyMonth)
		}
		if income < 1-tol {
			return false
		}
	}
	return true
}
