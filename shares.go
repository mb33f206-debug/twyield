package main

// shares.go — 存股規劃：把配置金額換成整數股，再檢查分散上限、補充保費和入帳目標。
//
// 分散上限的整數股版本：至少持有 K 檔；每一檔少買一股後不超過實際本金的 1/K，而且一股本身也不能超過 1/K。
// 股數是整數，每檔剛好 1/K 通常做不到（只有 K 檔可選時，要每檔金額完全相同，
// 得買到所有股價的最小公倍數，動輒上億元），所以允許最後一股超出。
// 線性規劃的金額無條件進位後，除了一股就超過 1/K 的零頭（拿掉）之外都符合這條規則，之後只在規則內減少本金。
// 另外也試舊的做法（加買到每檔都不超過 1/K），兩者都符合規則，取本金少的。

import (
	"cmp"
	"math"
	"slices"
)

// 股價保留到小數第四位，用整數比較金額。
const priceScale = 10000

// shareRounder 用整數金額（股價 × priceScale）和浮點數收入，在整數股上找本金最少的組合。
type shareRounder struct {
	price   []int64     // 每股金額
	income  [][]float64 // 每股每月預估實領（平均每月時只有一格），已扣補充保費（保守估計；壓在 2 萬以下的不扣）
	want    []float64   // 連續解換算成的股數（沒用到的是 0）
	lo, hi  []int64     // 必選的最低股數、股數上限（壓在 2 萬以下的見 underCap，以及浮點數可精確表示的範圍）
	n       []int64     // 目前股數
	got     []float64   // 目前每月（或平均每月）預估實領
	capital int64
	held    int
	spread  int64
	need    float64 // 每月（或平均每月）至少要領到多少：目標減掉比較誤差，比最後用 holding 重算時（目標的 1e-9）嚴
	drops   int     // 這一輪 improve 少買過幾次，超過 maxDrops 就停（結果仍符合規則）
}

// maxDrops 限制 improve 一股一股少買的次數：正常情況只需要幾十次，
// 等比例放大很多倍的組合才會需要上百萬次，這時寧可停在比較貴但符合規則的組合，也不要讓請求卡住。
const maxDrops = 1 << 16

// roundPortfolio 將連續解換成整數股：先無條件進位，再在分散規則、保費上限、必選股數及入帳目標內減少本金，
// 最後用實際持股重新驗證。
func roundPortfolio(pool []Candidate, amounts []float64, o PlanOpts, spread int) portfolio {
	if amounts == nil || spread < 1 {
		return portfolio{}
	}
	r := newShareRounder(pool, amounts, o, spread)
	if r == nil {
		return portfolio{}
	}
	required := 0
	for _, c := range pool {
		if o.Required[c.Code] > 0 {
			required++
		}
	}
	if required != len(o.Required) {
		return portfolio{}
	}
	r.start(1)
	ceil := slices.Clone(r.n)
	reset := func() {
		for i, n := range ceil {
			r.set(i, n)
		}
	}
	var best portfolio
	keep := func(improve bool) {
		if improve {
			r.improve()
		}
		if q := r.portfolio(pool, o); len(q.Holdings) > 0 && (len(best.Holdings) == 0 || q.Capital < best.Capital) {
			best = q
		}
	}
	if r.dropSingles(); r.repair() {
		keep(true)
	} else {
		// 拿掉後湊不齊 K 檔或收入（例如只有 K 檔可選）：改成留著它、加買其他檔讓它不超過 1/K，
		// 或是把連續解等比例放大，兩種都試，取本金少的。
		if reset(); r.repair() {
			keep(true)
		}
		if r.scale() {
			keep(true)
		}
	}
	// 舊的嚴格做法在股價很高、目標很小時偶爾比較便宜，或是上面找不到時仍找得到。
	if reset(); r.topUp() {
		keep(false)
	}
	return best
}

// dropSingles 拿掉連續解只配到不到一股、一股又超過 1/K 的標的（之後再補收入）。
// 用拿掉前的本金一起判斷，結果才不受候選順序影響。
func (r *shareRounder) dropSingles() {
	capital := r.capital
	for i, n := range r.n {
		if n == 1 && r.lo[i] == 0 && !r.fits(i, 1, capital) {
			r.set(i, 0)
		}
	}
}

// start 把連續解放大 scale 倍後無條件進位成股數，再套用必選股數和股數上限。
func (r *shareRounder) start(scale float64) {
	for i, w := range r.want {
		var shares int64
		if w > 0 {
			shares = int64(min(math.Ceil(scale*w-1e-9), float64(r.hi[i])))
		}
		r.set(i, min(max(shares, r.lo[i]), r.hi[i]))
	}
}

func (r *shareRounder) feasible() bool {
	return r.held >= int(r.spread) && r.incomeOK() && r.capOK()
}

// scale 是補不齊時的退路：一股就超過 1/K 的標的拿不掉時，本金至少要 K 股那麼多，
// 所以把連續解等比例放大（收入只會更多），找出符合分散規則的最小倍數。
// 有股數上限時可行的倍數不一定連續（例如只有 1.5 倍左右可行），所以每次只放大 2 的 1/32 次方。
func (r *shareRounder) scale() bool {
	step := math.Pow(2, 1.0/32)
	bad, good := 1.0, 0.0
	for s := step; s <= 1<<30; s *= step {
		if r.start(s); r.feasible() {
			good = s
			break
		}
		bad = s
	}
	if good == 0 {
		return false
	}
	for range 30 {
		mid := (bad + good) / 2
		if r.start(mid); r.feasible() {
			good = mid
		} else {
			bad = mid
		}
	}
	r.start(good)
	return r.feasible()
}

func newShareRounder(pool []Candidate, amounts []float64, o PlanOpts, spread int) *shareRounder {
	slots := periods(o.EveryMonth)
	r := &shareRounder{
		price: make([]int64, len(pool)), income: make([][]float64, len(pool)), want: make([]float64, len(pool)),
		lo: make([]int64, len(pool)), hi: make([]int64, len(pool)), n: make([]int64, len(pool)),
		got: make([]float64, slots), spread: int64(spread), need: o.Monthly - o.Monthly*1e-12,
	}
	for i, c := range pool {
		price := int64(math.Round(c.Price * priceScale))
		if price <= 0 {
			return nil
		}
		r.price[i] = price
		if amounts[i] > 1e-9 {
			r.want[i] = amounts[i] * o.Monthly / c.Price
		}
		r.hi[i] = int64(1<<53-1) / price
		if c.underCap(o) {
			if n := c.maxShares(); n >= 0 {
				r.hi[i] = min(r.hi[i], int64(n))
			}
		}
		r.lo[i] = int64(o.Required[c.Code])
		if r.lo[i] > r.hi[i] {
			return nil
		}
		r.income[i] = make([]float64, slots)
		for m := range slots {
			r.income[i][m] = c.Price * c.monthRate(m, o.EveryMonth)
		}
	}
	return r
}

// set 把第 i 檔改成 shares 股，同步更新本金、收入和持有檔數。
func (r *shareRounder) set(i int, shares int64) {
	d := shares - r.n[i]
	if d == 0 {
		return
	}
	switch {
	case r.n[i] == 0:
		r.held++
	case shares == 0:
		r.held--
	}
	r.n[i] = shares
	r.capital += d * r.price[i]
	for m, x := range r.income[i] {
		r.got[m] += float64(d) * x
	}
}

// fits 是分散規則：第 i 檔買 n 股時，少買一股後（只買一股時就是這一股）乘上 K 不超過本金。
func (r *shareRounder) fits(i int, n, capital int64) bool {
	return n == 0 || r.spread*max(n-1, 1)*r.price[i] <= capital
}

func (r *shareRounder) capOK() bool {
	for i, n := range r.n {
		if !r.fits(i, n, r.capital) {
			return false
		}
	}
	return true
}

func (r *shareRounder) incomeOK() bool {
	for _, g := range r.got {
		if g < r.need {
			return false
		}
	}
	return true
}

// repair 處理進位後仍不符合的情況（拿掉零頭、浮點誤差）：
// 每次在不違反分散規則的前提下加買一股，最多加買有限次數。
func (r *shareRounder) repair() bool {
	for range 1000 + 8*len(r.n) {
		if r.feasible() {
			return true
		}
		incomeOK := r.incomeOK()
		best, bestScore := -1, 0.0
		for i, n := range r.n {
			// 加買一股後這一檔仍要符合分散規則。
			if n >= r.hi[i] || !r.fits(i, n+1, r.capital+r.price[i]) {
				continue
			}
			score := 0.0
			switch {
			case r.held < int(r.spread):
				if n > 0 {
					continue
				}
				score = slices.Max(r.income[i]) / float64(r.price[i])
			case !incomeOK:
				for m, g := range r.got {
					if g < r.need {
						score += min(r.income[i][m], r.need-g)
					}
				}
				score /= float64(r.price[i])
			default: // 本金不夠分散：加買收入最高的
				score = 1 + slices.Max(r.income[i])/float64(r.price[i])
			}
			if score > bestScore {
				best, bestScore = i, score
			}
		}
		if best < 0 {
			return false
		}
		r.set(best, r.n[best]+1)
	}
	return false
}

// improve 在分散規則、持有檔數、股數上下限及每月入帳目標內減少本金：
// 先由貴到便宜能少買就少買；再換股（bestSwap），換完再少買；換不了時試 perturb。
// 只在連續解用到的和目前持有的標的之間調整，本金每一步都變少，所以一定會停。
func (r *shareRounder) improve() {
	var active []int
	for i, n := range r.n {
		if n > 0 || r.want[i] > 0 {
			active = append(active, i)
		}
	}
	slices.SortFunc(active, func(a, b int) int { return cmp.Compare(r.price[b], r.price[a]) })
	r.drops = 0
	for range 4*len(active) + 16 {
		r.trim(active)
		i, j, add := r.bestSwap(active)
		if i < 0 {
			if len(active) > 24 || !r.perturb(active) {
				return
			}
			continue
		}
		r.set(i, r.n[i]-1)
		r.set(j, r.n[j]+add)
	}
}

// bestSwap 找出能省最多的一步：第 i 檔少一股、第 j 檔加買最少的 add 股補足各月收入；找不到時 i 是 -1。
func (r *shareRounder) bestSwap(active []int) (bestI, bestJ int, bestAdd int64) {
	bestI, bestJ = -1, -1
	var bestGain int64
	short := make([]float64, len(r.got)) // 第 i 檔少一股後各月的缺口
	for _, i := range active {
		if r.n[i] <= r.lo[i] || r.price[i] <= bestGain {
			continue
		}
		for m, g := range r.got {
			short[m] = r.need - (g - r.income[i][m])
		}
		for _, j := range active {
			if j == i || r.n[j] >= r.hi[j] {
				continue
			}
			add := r.sharesToCover(j, short)
			if add <= 0 || add > r.hi[j]-r.n[j] || r.price[i]-add*r.price[j] <= bestGain {
				continue
			}
			if r.tryMove(active, i, j, add) {
				bestGain, bestI, bestJ, bestAdd = r.price[i]-add*r.price[j], i, j, add
			}
		}
	}
	return bestI, bestJ, bestAdd
}

// perturb 處理標的少、每檔股數少時一步換不過去的情況：先加買某一檔一股再少買，本金變少就留下。
func (r *shareRounder) perturb(active []int) bool {
	saved := make([]int64, len(active))
	for k, i := range active {
		saved[k] = r.n[i]
	}
	before := r.capital
	for _, j := range active {
		if r.n[j] >= r.hi[j] || !r.fits(j, r.n[j]+1, r.capital+r.price[j]) {
			continue
		}
		r.set(j, r.n[j]+1)
		r.trim(active)
		if r.capital < before && r.feasible() {
			return true
		}
		for k, i := range active {
			r.set(i, saved[k])
		}
	}
	return false
}

// trim 由貴到便宜，收入和規則允許時就少買一股。
func (r *shareRounder) trim(active []int) {
	for changed := true; changed; {
		changed = false
		for _, i := range active {
			for r.drops < maxDrops && r.canDrop(i) && r.dropOne(active, i) {
				changed = true
			}
		}
	}
}

// canDrop：第 i 檔少一股後每月收入仍達標。
func (r *shareRounder) canDrop(i int) bool {
	if r.n[i] <= r.lo[i] {
		return false
	}
	for m, g := range r.got {
		if g-r.income[i][m] < r.need {
			return false
		}
	}
	return true
}

// dropOne 少買第 i 檔一股。本金變少後其他檔超過 1/K 時，那些檔也跟著少買一股（整體降一階）；
// 收入、持有檔數或必選股數不允許時全部還原。持有的標的都在 active 裡，所以 active 都符合就是全部符合。
func (r *shareRounder) dropOne(active []int, i int) bool {
	r.drops++
	undo := []int{i}
	r.set(i, r.n[i]-1)
cascade:
	for r.incomeOK() && r.held >= int(r.spread) {
		over := false
		for _, k := range active {
			if r.fits(k, r.n[k], r.capital) {
				continue
			}
			if r.n[k] <= r.lo[k] {
				break cascade
			}
			over = true
			r.set(k, r.n[k]-1)
			undo = append(undo, k)
		}
		if !over {
			return true
		}
	}
	for _, k := range undo {
		r.set(k, r.n[k]+1)
	}
	return false
}

// sharesToCover 回傳第 j 檔最少要加買幾股才能補足各月的缺口；補不了時回傳 0。
func (r *shareRounder) sharesToCover(j int, short []float64) int64 {
	var need int64
	for m, s := range short {
		if s <= 0 {
			continue
		}
		x := r.income[j][m]
		if x <= 0 {
			return 0
		}
		k := math.Ceil(s / x)
		if k > float64(r.hi[j]) {
			return 0
		}
		need = max(need, int64(k))
	}
	return need
}

// tryMove 檢查「第 i 檔少一股、第 j 檔多 add 股」後的持有檔數和分散規則（收入已由呼叫端確認）。
// 持有的標的都在 active 裡。
func (r *shareRounder) tryMove(active []int, i, j int, add int64) bool {
	held := r.held
	if r.n[i] == 1 {
		held--
	}
	if j >= 0 && r.n[j] == 0 {
		held++
	}
	if held < int(r.spread) {
		return false
	}
	capital := r.capital - r.price[i]
	if j >= 0 {
		capital += add * r.price[j]
	}
	for _, k := range active {
		n := r.n[k]
		switch k {
		case i:
			n--
		case j:
			n += add
		}
		if !r.fits(k, n, capital) {
			return false
		}
	}
	return true
}

// portfolio 用實際持股重算金額、年領、保費和各月入帳，並再檢查一次所有條件。
func (r *shareRounder) portfolio(pool []Candidate, o PlanOpts) portfolio {
	if !r.capOK() || r.held < int(r.spread) {
		return portfolio{}
	}
	var p portfolio
	for i, n := range r.n {
		if n == 0 {
			continue
		}
		h := holding(pool[i], int(n))
		if pool[i].underCap(o) && h.Premium > 0 {
			return portfolio{}
		}
		for m, x := range h.ByMonth {
			p.ByMonth[m] += x
		}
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
	if income < o.Monthly*(1-1e-9) {
		return portfolio{}
	}
	return p
}

// topUp 是舊的嚴格做法：加買股數，直到最大一檔乘上 K 不超過本金（每檔都不超過 1/K）。
// 只有 K 檔可買時要每檔金額完全相同（得買到股價的最小公倍數），直接放棄。
func (r *shareRounder) topUp() bool {
	var largest int64
	available := 0
	for i, n := range r.n {
		largest = max(largest, n*r.price[i])
		if r.hi[i] > 0 {
			available++
		}
	}
	switch {
	case r.capital == 0 || available < int(r.spread):
		return false
	case r.spread*largest <= r.capital:
		return true
	case available == int(r.spread):
		return false
	}
	// 限制搜尋次數，避免股價互質且多檔已碰到股數上限時反覆追平。
	for range 2*len(r.n) + 64 {
		gap := r.spread*largest - r.capital
		var add, next int64
		best := -1
		for i, n := range r.n {
			if n >= r.hi[i] {
				continue
			}
			room := min(r.hi[i], largest/r.price[i]) - n
			if room == 0 {
				if cost := (n + 1) * r.price[i]; next == 0 || cost < next {
					next = cost
				}
				continue
			}
			amount := min(room, (gap+r.price[i]-1)/r.price[i]) * r.price[i]
			// 可以補滿就選超出最少的，否則先補能買最多的那檔。
			if add < gap && amount > add || amount >= gap && amount < add {
				best, add = i, amount
			}
		}
		if best < 0 {
			if next == 0 {
				return false
			}
			largest = next // 每一檔都得超過目前的最大金額才買得下一股：提高目標
			continue
		}
		r.set(best, r.n[best]+add/r.price[best])
		if r.capital >= r.spread*largest {
			return true
		}
	}
	return false
}
