package main

// average.go — 存股規劃「全年平均每月」的配置：依配置用殖利率由高到低買，
// 沒有個別上限時取前 K 檔等額；有上限（避開補充保費）時逐步加本金，算不出來才改用線性規劃。

import (
	"cmp"
	"slices"
)

// yieldOrder 依配置用殖利率由高到低排列索引，同值保留傳入順序。
func yieldOrder(cands []Candidate) []int {
	order := make([]int, len(cands))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int {
		return cmp.Compare(cands[j].lp, cands[i].lp)
	})
	return order
}

// allocateAverage 處理全年平均每月一元的配置。殖利率用百分比，所以本金乘殖利率要達到 12 × 100。
func allocateAverage(cands []Candidate, spread int, caps []float64) []float64 {
	const target = 1200.0
	order := yieldOrder(cands)

	// 沒有個別金額上限時，最高的前 spread 檔等額配置即可。
	var topRate float64
	for _, i := range order[:spread] {
		topRate += cands[i].lp
	}
	if topRate <= 0 {
		return nil
	}
	limit := target / topRate
	amounts := make([]float64, len(cands))
	if caps == nil {
		for _, i := range order[:spread] {
			amounts[i] = limit
		}
		return amounts
	}
	if cands[order[len(order)-1]].lp < 0 {
		return allocateLP(cands, false, spread, caps)
	}

	// limit 是本金的 1/spread。給定本金時，依殖利率由高到低依序買滿，可得到最高收入。
	// 隨 limit 增加，每檔至多碰到一次金額上限，最後一檔也只會往後移。
	for step := 0; step <= 2*len(order); step++ {
		left := limit * float64(spread)
		slots := spread
		var income, slope float64
		for _, i := range order {
			rate := cands[i].lp
			amounts[i] = min(left, limit, caps[i])
			income += amounts[i] * rate
			left -= amounts[i]
			if left == 0 {
				// limit 每增加一元，尚未碰到上限的各檔多買一元，其餘都給最後一檔。
				slope += float64(slots) * rate
				break
			}
			if limit < caps[i] {
				slope += rate
				slots--
			}
		}
		if left > limit*1e-10 {
			return nil // 已經放不滿本金，繼續增加本金只會更難分散
		}
		if income >= target-1e-10 {
			return amounts
		}
		if slope <= 0 {
			return nil
		}
		// 最高收入的斜率只會下降，依當前斜率補足缺口得到下一個本金下界。
		limit += (target - income) / slope
	}
	return allocateLP(cands, false, spread, caps)
}
