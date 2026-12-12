package main

// shares.go — 存股規劃：把配置金額換成整數股，再檢查分散上限、補充保費和入帳目標。

import (
	"math"
	"slices"
)

// 股價保留到小數第四位，用整數判斷金額是否剛好相等。
const priceScale = 10000

type shareOrder struct {
	price int64
	count int64
	limit int64
}

// roundPortfolio 將連續解換成股數，再用實際持股驗證分散上限、保費及入帳目標。
func roundPortfolio(pool []Candidate, amounts []float64, o PlanOpts, spread int) portfolio {
	if amounts == nil {
		return portfolio{}
	}
	orders := make([]shareOrder, len(pool))
	required := 0
	for i, c := range pool {
		price := int64(math.Round(c.Price * priceScale))
		if price <= 0 {
			return portfolio{}
		}
		// 限制在浮點數可精確表示的整數範圍內。
		limit := int64(1<<53-1) / price
		if o.NHI == nhiAvoid {
			if n := c.maxShares(); n >= 0 {
				limit = min(limit, int64(n))
			}
		}
		var shares int64
		if amounts[i] > 1e-9 {
			shares = int64(math.Ceil(amounts[i]*o.Monthly/c.Price - 1e-9))
		}
		if floor := int64(o.Required[c.Code]); floor > 0 {
			if floor > limit {
				return portfolio{}
			}
			shares = max(shares, floor)
			required++
		}
		orders[i] = shareOrder{price, min(shares, limit), limit}
	}
	if required != len(o.Required) || !balanceShares(orders, int64(spread)) {
		return portfolio{}
	}
	var p portfolio
	var largest float64
	for i, order := range orders {
		if order.count == 0 {
			continue
		}
		h := holding(pool[i], int(order.count))
		if o.NHI == nhiAvoid && h.Premium > 0 {
			return portfolio{}
		}
		for m, share := range h.Share {
			p.ByMonth[m] += (h.Annual - h.Premium) * share
		}
		largest = max(largest, h.Cost)
		p.Capital += h.Cost
		p.Annual += h.Annual
		p.Premium += h.Premium
		p.Holdings = append(p.Holdings, h)
	}
	p.Net = p.Annual - p.Premium
	income := p.Net / 12
	if o.EveryMonth {
		income = slices.Min(p.ByMonth[:])
	}
	if income+1e-7 < o.Monthly || largest*float64(spread) > p.Capital+1e-7 {
		return portfolio{}
	}
	return p
}

// 最大持股金額乘上分散檔數，便是符合占比限制所需的最低總額。
// 優先在現有上限內補足差額。若股價使所有標的都無法加買，才提高上限。
func balanceShares(orders []shareOrder, spread int64) bool {
	var total, largest, available int64
	for _, o := range orders {
		cost := o.price * o.count
		total += cost
		largest = max(largest, cost)
		if o.limit > 0 {
			available++
		}
	}
	if total == 0 || available < spread {
		return false
	}
	if spread*largest <= total {
		return true
	}
	if available == spread {
		return equalizeShares(orders, largest)
	}
	// 限制搜尋次數，避免股價互質且多檔已碰到股數上限時反覆追平。
	for range 2*len(orders) + 64 {
		gap := spread*largest - total
		var add, next int64
		best := -1
		for i, o := range orders {
			if o.count >= o.limit {
				continue
			}
			room := min(o.limit, largest/o.price) - o.count
			if room == 0 {
				cost := (o.count + 1) * o.price
				if next == 0 || cost < next {
					next = cost
				}
				continue
			}
			amount := min(room, (gap+o.price-1)/o.price) * o.price
			// 可以補滿就選超出最少的，否則先補能買最多的那檔。
			if add < gap && amount > add || amount >= gap && amount < add {
				best, add = i, amount
			}
		}
		if best < 0 {
			if next == 0 {
				return false
			}
			largest = next
			continue
		}
		orders[best].count += add / orders[best].price
		total += add
		if total >= spread*largest {
			return true
		}
	}
	return false
}

// 剛好只有 K 檔可買時，必須等額。用最小公倍數一次找到可買的共同金額。
func equalizeShares(orders []shareOrder, largest int64) bool {
	multiple := int64(1)
	for _, o := range orders {
		if o.limit == 0 {
			continue
		}
		a, b := multiple, o.price
		for b != 0 {
			a, b = b, a%b
		}
		if multiple/a > o.limit {
			return false
		}
		multiple = multiple / a * o.price
	}
	cost := (largest + multiple - 1) / multiple * multiple
	for i, o := range orders {
		if o.limit > 0 {
			if cost/o.price > o.limit {
				return false
			}
			orders[i].count = cost / o.price
		}
	}
	return true
}
