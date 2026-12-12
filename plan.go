package main

// plan.go — 存股規劃：輸入每個月想領多少股息，從股票和 ETF 裡，
// 估算達到月領目標所需的本金和各檔股數。
//
// 「近一年」只用各市場收盤日往回 12 個月已除息的現金股利。特別股利也全數計入，
// 不含未來預告，不套用下列多年穩定性篩選及中位數上限。
//
// 哪些算「穩定配息」（每一項都要符合）：
//   - 最近 N 個完整年度（N = 3、5 或 10）每一年都有配現金
//   - 最近 400 天內配過息，或已經公告下一次：代表現在還在配
//   - 這些年度的配息都拆得出現金（上市「權息」要等明細補抓好）
//   - 近 N 年含息報酬不是負的（預設）：股價跌掉的比領到的股息還多，就是「賺股息、賠價差」
//   - 配息不能忽高忽低（預設）：最差那一年的殖利率至少要有中位數的一半
//
// 每年預估能領多少（保守殖利率）取下面兩個比較低的：
//   - 最近一年配息 ÷ 現在股價：反映現在的配息和股價，股價漲多了、配息變少了都會變低
//   - 近 N 年殖利率的中位數：某一年賣地、賣廠發特別股利，中位數不會被拉高（平均數會）
//
// ETF 的配息有一部分來自「收益平準金」時（申購的錢裡預先留下來配息用的，配出來等於拿回本金），
// 預設把這部分從試算殖利率扣掉，不算收入。
//
// 二代健保補充保費：單次給付的股利所得、利息所得達 2 萬元，扣 2.11%。股票的現金股利全部算（配股以面額 10 元算），
// ETF 只算股利所得和國內的利息所得（收益平準金、資本利得不算；只配海外所得的 ETF 不扣）。兩種處理方式：
//   - 扣掉：假設每一筆都會被扣，用扣完的殖利率配置；實際上小筆的不會扣，領到的會比目標多一點
//   - 避開：限制每一檔的股數，讓每一筆要算補充保費的金額都不到 2 萬元（以最近一年的實際配息估算）
//
// 配置：依股價換成整數股，補足分散所需的股數，每檔最多占實際本金的 1/K。
//   平均每月：全年領的錢 ÷ 12 要達到目標
//   每個月都要入帳：12 個月每個月預估入帳都要達到目標（入帳月份以除息月份的下一個月估算）

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	nhiDeduct = "deduct" // 扣掉補充保費（預設）
	nhiAvoid  = "avoid"  // 每一筆都壓在 2 萬元以下

	nhiRate      = 0.0211 // 二代健保補充保費費率
	nhiThreshold = 20000  // 單次給付達 2 萬元才扣
	parValue     = 10.0   // 配股以面額 10 元算進股利所得

	planPool = 80 // 先取配置用殖利率最高的 80 檔，再補必選股及各月份需要的標的

	reasonPendingDetail = "配股配息的現金明細還在補抓"
)

type PlanOpts struct {
	Monthly    float64         `json:"monthly"`            // 每個月想領多少（元）
	EveryMonth bool            `json:"everyMonth"`         // true：每個月都要入帳；false：全年平均每月
	Years      int             `json:"years"`              // 1 看近 12 個月，3、5、10 看連續配息的完整年度
	Kind       string          `json:"kind"`               // "" / "ETF" / "股票"
	Spread     int             `json:"spread"`             // 至少分散幾檔（每一檔最多占 1/Spread）
	KeepLoss   bool            `json:"keepLoss"`           // 含息報酬是負的也列入
	KeepUneven bool            `json:"keepUneven"`         // 配息忽高忽低的也列入
	CountEq    bool            `json:"countEq"`            // 收益平準金也算收入
	NHI        string          `json:"nhi"`                // nhiDeduct / nhiAvoid
	Exclude    map[string]bool `json:"-"`                  // 使用者排除的代號
	Required   map[string]int  `json:"required,omitempty"` // 必選代號及最低持股股數
}

// payment 是最近一年的一次配息（每股）。
type payment struct {
	cash float64 // 現金（元）
	subj float64 // 要算二代健保補充保費的部分（元）
	raw  float64 // 同上，但沒有換算股票分割：壓 2 萬時用這個，大跌被誤認成分割時也壓得住
}

// Candidate 是一檔符合試算條件的標的。
type Candidate struct {
	Code      string      `json:"code"`
	Name      string      `json:"name"`
	Market    string      `json:"market"`
	Kind      string      `json:"kind"`
	Price     float64     `json:"price"`
	Est       float64     `json:"est"`       // 試算殖利率（%）
	CurYield  float64     `json:"curYield"`  // 最近一年配息 ÷ 現價（%）
	MedYield  float64     `json:"medYield"`  // 近 N 年殖利率中位數（%）
	MinYield  float64     `json:"minYield"`  // 近 N 年最低的一年（%）
	TotalRet  *float64    `json:"totalRet"`  // 近 N 年含息報酬（%）：股價漲跌加上領到的現金（不再投入），配股算進股數
	Freq      int         `json:"freq"`      // 一年配幾次
	Streak    int         `json:"streak"`    // 到去年為止連續幾年有配現金
	StreakAll bool        `json:"streakAll"` // 資料庫最早的一年也有配，實際可能更久
	Months    []int       `json:"months"`    // 預估入帳月份（1–12）
	Note      string      `json:"note,omitempty"`
	Share     [12]float64 `json:"share"`              // 一年的配息在各月份入帳的比例
	Mix       *DistMix    `json:"mix,omitempty"`      // ETF 最近一年配息的來源組成（依金額加權，%）
	Overseas  bool        `json:"overseas,omitempty"` // ETF 只配海外所得，不扣二代健保
	Taxable   float64     `json:"taxable"`            // 每配 1 元現金，有多少要算二代健保補充保費

	pays []payment // 最近一年每一次配息
	lp   float64   // 配置時用的殖利率（%）：選「扣掉補充保費」時已經先扣掉
}

// Holding 是規劃結果裡的一檔。
type Holding struct {
	Candidate
	Shares  int     `json:"shares"`
	Cost    float64 `json:"cost"`
	Weight  float64 `json:"weight"`  // 占本金 %
	Annual  float64 `json:"annual"`  // 預估一年領多少（元，還沒扣補充保費）
	Premium float64 `json:"premium"` // 預估一年被扣的二代健保補充保費（元）
	MaxPay  float64 `json:"maxPay"`  // 預估單次最多入帳多少（元）
	MaxSubj float64 `json:"maxSubj"` // 其中要算補充保費的部分（元），不到 2 萬就不扣
}

type SpreadCost struct {
	Spread  int     `json:"spread"`
	Capital float64 `json:"capital"`
}

type ReasonCount struct {
	Reason string `json:"reason"`
	N      int    `json:"n"`
}

type portfolio struct {
	Holdings []Holding   `json:"holdings"`
	Capital  float64     `json:"capital"`
	Annual   float64     `json:"annual"`  // 預估一年領多少（還沒扣補充保費）
	Premium  float64     `json:"premium"` // 預估一年被扣的補充保費
	Net      float64     `json:"net"`     // 扣掉補充保費後一年領多少
	ByMonth  [12]float64 `json:"byMonth"` // 各月份預估入帳（扣掉補充保費後）
	Yield    float64     `json:"yield"`   // 整個組合的試算殖利率（%）
}

type Plan struct {
	PlanOpts
	portfolio
	DataDate      string        `json:"dataDate"`
	FromYear      int           `json:"fromYear,omitempty"`
	ToYear        int           `json:"toYear,omitempty"`
	Compare       []SpreadCost  `json:"compare"`
	AutoCapital   float64       `json:"autoCapital,omitempty"` // 相同條件下，取消所有必選股的試算本金
	Candidates    []Candidate   `json:"candidates"`            // 全部符合條件的，試算殖利率高到低
	Excluded      []Candidate   `json:"excluded"`              // 使用者排除的
	Reasons       []ReasonCount `json:"reasons"`               // 不符合條件的原因與檔數
	PendingDetail int           `json:"pendingDetail"`         // 等「權息」明細補抓才能判斷的檔數
	Total         int           `json:"total"`                 // 這個類型總共幾檔
	Pool          int           `json:"pool"`                  // 實際拿來配置的檔數
	Warn          string        `json:"warn,omitempty"`
}

// planCandidates 挑出拿來配置的標的：配置用殖利率最高的 size 檔。
// 每個月都要入帳時，再加上每個月份入帳最多的前 15 檔，不然月配、季配的 ETF 可能被高殖利率的年配股擠掉。
func planCandidates(cands []Candidate, o PlanOpts, size int) []Candidate {
	if len(cands) <= size {
		return cands
	}
	order := yieldOrder(cands)
	pool := make([]Candidate, size)
	for i, index := range order[:size] {
		pool[i] = cands[index]
	}
	if !o.EveryMonth && len(o.Required) == 0 {
		return pool
	}
	in := map[string]bool{}
	for _, c := range pool {
		in[c.Code] = true
	}
	for _, c := range cands {
		if o.Required[c.Code] > 0 && !in[c.Code] {
			in[c.Code] = true
			pool = append(pool, c)
		}
	}
	if !o.EveryMonth {
		return pool
	}
	idx := make([]int, len(cands))
	for m := 0; m < 12; m++ {
		copy(idx, order)
		sort.SliceStable(idx, func(a, b int) bool {
			return cands[idx[a]].lp*cands[idx[a]].Share[m] > cands[idx[b]].lp*cands[idx[b]].Share[m]
		})
		for _, i := range idx[:min(15, len(idx))] {
			if c := cands[i]; c.Share[m] > 0 && !in[c.Code] {
				in[c.Code] = true
				pool = append(pool, c)
			}
		}
	}
	return pool
}

// planCache 只存篩選結果及每個分散檔數的一份連續解，股數與實領金額每次依目標重算。
type planCache struct {
	base      Plan
	pool      []Candidate
	solutions map[int]solution
}

type solution struct {
	monthly  float64
	poolSize int
	used     []Candidate
	amounts  []float64
}

func (cache *planCache) matches(o PlanOpts) bool {
	f := cache.base.PlanOpts
	return f.Years == o.Years && f.Kind == o.Kind && f.NHI == o.NHI && f.EveryMonth == o.EveryMonth &&
		f.KeepLoss == o.KeepLoss && f.KeepUneven == o.KeepUneven && f.CountEq == o.CountEq &&
		maps.Equal(f.Exclude, o.Exclude) && maps.Equal(f.Required, o.Required)
}

func screenCandidates(v *View, o PlanOpts) *planCache {
	o.Exclude = maps.Clone(o.Exclude)
	o.Required = maps.Clone(o.Required)
	p := Plan{PlanOpts: o, DataDate: v.DataDate}
	if o.Years != 1 {
		p.ToYear = v.end.Year() - 1
		p.FromYear = p.ToYear - o.Years + 1
	}
	reasons := map[string]int{}
	blocked := make(map[string]string, len(o.Required))
	for code := range o.Required {
		blocked[code] = "總表中找不到這個代號"
	}
	for i := range v.Rows {
		r := &v.Rows[i]
		if o.Kind != "" && r.Kind != o.Kind {
			if o.Required[r.Code] > 0 {
				blocked[r.Code] = "標的類型不符，請改選「股票和 ETF」"
			}
			continue
		}
		p.Total++
		c, why := evalCandidate(v, r, o)
		switch {
		case why != "":
		case o.Years != 1 && !o.KeepUneven && c.MinYield < c.MedYield/2:
			why = "配息忽高忽低（最差一年不到中位數的一半）"
		case o.Years != 1 && !o.KeepLoss && c.TotalRet != nil && *c.TotalRet < 0:
			why = fmt.Sprintf("近 %d 年含息報酬是負的（賺股息、賠價差）", o.Years)
		}
		if minShares := o.Required[c.Code]; minShares > 0 {
			limit := c.maxShares()
			switch {
			case why != "":
				blocked[c.Code] = why
			case o.Exclude[c.Code]:
				blocked[c.Code] = "已排除，請先加回"
			case o.NHI == nhiAvoid && limit >= 0 && minShares > limit:
				blocked[c.Code] = fmt.Sprintf("選「每筆壓在 2 萬以下」時最多可買 %d 股，請降低股數或改選「扣掉補充保費」", limit)
			default:
				delete(blocked, c.Code)
			}
		}
		switch {
		case why != "":
			reasons[why]++
		case o.Exclude[c.Code]:
			p.Excluded = append(p.Excluded, c)
		default:
			p.Candidates = append(p.Candidates, c)
		}
	}
	p.PendingDetail = reasons[reasonPendingDetail]
	for k, n := range reasons {
		p.Reasons = append(p.Reasons, ReasonCount{k, n})
	}
	sort.Slice(p.Reasons, func(i, j int) bool { // 檔數一樣時依原因排，每次順序才固定
		a, b := p.Reasons[i], p.Reasons[j]
		return a.N > b.N || a.N == b.N && a.Reason < b.Reason
	})
	sort.SliceStable(p.Candidates, func(i, j int) bool { return p.Candidates[i].Est > p.Candidates[j].Est })

	if len(blocked) > 0 {
		var messages []string
		for _, code := range slices.Sorted(maps.Keys(blocked)) {
			messages = append(messages, code+" "+blocked[code])
		}
		p.Warn = "必選股未能納入，請調整設定或解除必選。" + strings.Join(messages, "。")
	}
	return newPlanCache(p)
}

func newPlanCache(p Plan) *planCache {
	return &planCache{base: p, pool: planCandidates(p.Candidates, p.PlanOpts, planPool), solutions: make(map[int]solution)}
}

func (cache *planCache) allocation(o PlanOpts, k int) solution {
	// 每檔的金額上限或最低股數是固定的，改月領目標就不能等比例縮放。
	if s, ok := cache.solutions[k]; ok && (s.monthly == o.Monthly || o.NHI != nhiAvoid && len(o.Required) == 0) {
		return s
	}
	pool := cache.pool
	used, y := solve(pool, o, k)
	if y == nil && o.NHI == nhiAvoid && len(pool) < len(cache.base.Candidates) {
		pool = planCandidates(cache.base.Candidates, o, 3*planPool)
		used, y = solve(pool, o, k)
	}
	s := solution{monthly: o.Monthly, poolSize: len(pool), used: used, amounts: y}
	cache.solutions[k] = s
	return s
}

func buildPlan(v *View, o PlanOpts) *Plan {
	v.planMu.Lock()
	defer v.planMu.Unlock()
	if v.planning == nil || !v.planning.matches(o) {
		v.planning = screenCandidates(v, o)
	}
	cache := v.planning
	p := cache.base
	p.PlanOpts = o
	p.Pool = len(cache.pool)
	if p.Warn != "" {
		return &p
	}
	if len(cache.pool) == 0 {
		p.Warn = "沒有符合條件的標的，請檢查配息資料、標的類型或排除清單"
		return &p
	}
	k := o.Spread
	if len(cache.pool) < k {
		p.Warn = fmt.Sprintf("符合條件的只有 %d 檔，無法分散到 %d 檔。請降低分散檔數或放寬篩選條件。", len(cache.pool), k)
		return &p
	}
	s := cache.allocation(o, k)
	p.Pool = s.poolSize
	if s.amounts == nil {
		withoutCap := o
		withoutCap.NHI = nhiDeduct
		switch {
		case o.NHI == nhiAvoid && allocatePlan(s.used, withoutCap, k) != nil:
			p.Warn = fmt.Sprintf("每筆壓在 2 萬以下時，無法同時達到每月 %.0f 元和持股條件。請調低目標、減少必選股數或改選「扣掉補充保費」。", o.Monthly)
		case o.EveryMonth:
			p.Warn = "這些標的湊不出每個月都有入帳的組合，改用「平均每月」試試"
		default:
			p.Warn = "算不出來，試試放寬條件"
		}
		return &p
	}
	p.portfolio = roundPortfolio(s.used, s.amounts, o, k)
	if len(p.Holdings) == 0 {
		p.Warn = "換算成整數股後，找不到同時滿足入帳目標和分散上限的組合。請調整分散檔數或放寬篩選條件。"
		return &p
	}
	for i := range p.Holdings {
		p.Holdings[i].Weight = p.Holdings[i].Cost / p.Capital * 100
	}
	sort.Slice(p.Holdings, func(i, j int) bool { return p.Holdings[i].Cost > p.Holdings[j].Cost })
	p.Yield = p.Annual / p.Capital * 100
	if len(o.Required) > 0 {
		// 取消必選後重建一般候選池，讓比較基準和手動解除全部必選時相同。
		auto := cache.base
		auto.Required = nil
		auto.Monthly = o.Monthly
		base := newPlanCache(auto).allocation(auto.PlanOpts, k)
		p.AutoCapital = roundPortfolio(base.used, base.amounts, auto.PlanOpts, k).Capital
	}

	// 比較表和明細都用實際股數計算本金。
	p.Compare = append(p.Compare, SpreadCost{k, p.Capital})
	for _, n := range []int{1, 3, 5, 10, 20} {
		if n == k || n > len(cache.pool) {
			continue
		}
		alternative := cache.allocation(o, n)
		if other := roundPortfolio(alternative.used, alternative.amounts, o, n); other.Capital > 0 {
			p.Compare = append(p.Compare, SpreadCost{n, other.Capital})
		}
	}
	sort.Slice(p.Compare, func(i, j int) bool { return p.Compare[i].Spread < p.Compare[j].Spread })
	return &p
}

// holding 算出買 shares 股時的金額、預估年領、每次入帳與補充保費。
func holding(c Candidate, shares int) Holding {
	h := Holding{Candidate: c, Shares: shares, Cost: float64(shares) * c.Price}
	h.Annual = h.Cost * c.Est / 100
	// 每次入帳和補充保費用最近一年實際的配息算（年領用保守估計，保費寧可多估）
	n := float64(shares)
	for _, p := range c.pays {
		h.MaxPay = max(h.MaxPay, n*p.cash)
		subj := n * p.subj
		h.MaxSubj = max(h.MaxSubj, subj)
		if subj >= nhiThreshold {
			h.Premium += subj * nhiRate
		}
	}
	return h
}

// maxShares 是每一筆要算補充保費的金額都不到 2 萬元時，最多能買幾股（以最近一年的實際配息算）；不限時回傳 -1。
func (c Candidate) maxShares() int {
	m := 0.0
	for _, p := range c.pays {
		m = max(m, p.subj, p.raw)
	}
	if m <= 0 {
		return -1
	}
	return int(math.Ceil(nhiThreshold/m)) - 1
}

// capsFor 是選「避開補充保費」時每一檔最多能投入多少（以「每月目標 1 元」為單位），其他情況回傳 nil（不限）。
func capsFor(pool []Candidate, o PlanOpts) []float64 {
	if o.NHI != nhiAvoid {
		return nil
	}
	caps := make([]float64, len(pool))
	for j, c := range pool {
		if n := c.maxShares(); n < 0 {
			caps[j] = math.Inf(1)
		} else {
			caps[j] = float64(n) * c.Price / o.Monthly
		}
	}
	return caps
}

// checkHistory 只供多年模式使用。回傳最高的年度殖利率與平準金占比，供提示使用。
func (c *Candidate) checkHistory(v *View, r *ViewRow, o PlanOpts, mix map[string]*DistMix) (maxYield, maxEq float64, why string) {
	lastY := v.end.Year() - 1
	firstY := lastY - o.Years + 1
	if !v.coversYears(r, firstY, lastY) {
		return 0, 0, "歷年資料還沒抓齊"
	}

	// 投信有揭露組成時，預設從每一年的殖利率扣掉收益平準金。
	eqCash, eqYield := map[int]float64{}, map[int]float64{}
	if len(mix) > 0 {
		for _, d := range r.divs {
			if m := mix[d.Date]; m != nil && d.Cash > 0 {
				y := d.date.Year()
				eqCash[y] += d.Cash * m.Equalization / 100
				// 每筆除息前股價不同，平準金的殖利率也要逐筆計算。
				if rate, ok := d.Yield(); ok {
					eqYield[y] += rate * m.Equalization
				}
			}
		}
	}

	ys := make([]float64, 0, o.Years)
	for y := firstY; y <= lastY; y++ {
		s := r.byYear[y]
		switch {
		case s == nil || s.Cash <= 0:
			return 0, 0, fmt.Sprintf("近 %d 年有沒配現金的年度", o.Years)
		case s.Mixed:
			return 0, 0, reasonPendingDetail
		case s.noPrice:
			return 0, 0, "缺除息前股價"
		}
		yv := s.yield
		maxEq = max(maxEq, eqCash[y]/s.Cash*100)
		if !o.CountEq {
			yv = max(0, yv-eqYield[y])
		}
		ys = append(ys, yv)
	}
	for y := lastY; ; y-- {
		if !v.coversYears(r, y, y) {
			c.StreakAll = true
			break
		}
		if s := r.byYear[y]; s == nil || s.Cash <= 0 {
			break
		}
		c.Streak++
	}
	c.MinYield, c.MedYield = slices.Min(ys), median(ys)
	c.TotalRet = totalReturn(r.divs, firstY, v.end, c.Price)
	return slices.Max(ys), maxEq, ""
}

// planDividends 同時挑出試算用的現金股利與只配股的補充保費項目。
// 近一年模式保留期間內每一筆，多年模式則以近三年的配息頻率推算一年筆數。
func (r *ViewRow) planDividends(cutoff, end time.Time, oneYear bool) (recent []Div, stockOnly []payment, freq int) {
	freqFrom := end.AddDate(-3, 0, 0)
	var dates []time.Time
	for _, d := range r.divs {
		if d.date.After(end) {
			continue
		}
		if !oneYear && d.Cash > 0 && d.date.After(freqFrom) {
			dates = append(dates, d.date)
		}
		if !d.date.After(cutoff) {
			continue
		}
		switch {
		case d.Cash > 0 || oneYear && d.Mixed: // 尚未拆出現金的權息留給後續檢查
			recent = append(recent, d)
		case d.Stock > 0:
			s := parValue * d.Stock
			stockOnly = append(stockOnly, payment{subj: s, raw: s})
		}
	}
	if oneYear {
		return recent, stockOnly, len(recent)
	}
	if r.Next != nil {
		nd := mustDay(r.Next.Date)
		recent = append(recent, Div{Date: r.Next.Date, Cash: r.Next.Cash, Stock: r.Next.Stock, date: nd})
		dates = append(dates, nd)
	}
	freq = payFreq(dates)
	return recent[max(0, len(recent)-freq):], stockOnly[max(0, len(stockOnly)-freq):], freq
}

// evalCandidate 依選定的配息期間試算一檔標的，不符合時回傳原因。
func evalCandidate(v *View, r *ViewRow, o PlanOpts) (Candidate, string) {
	c := Candidate{Code: r.Code, Name: r.Name, Market: r.Market, Kind: r.Kind}
	if r.Close == nil || *r.Close <= 0 {
		return c, "沒有收盤價"
	}
	c.Price = *r.Close
	oneYear := o.Years == 1
	end := v.end
	cutoff := end.AddDate(0, 0, -400)
	if oneYear {
		if t := mustDay(r.Date); !t.IsZero() {
			end = t
		}
		cutoff = end.AddDate(-1, 0, 0)
		if cutoff.Month() != end.Month() { // 2/29 往前一年，從去年 3/1 開始計入。
			cutoff = cutoff.AddDate(0, 0, -1)
		}
		if !v.coversWindow(r, cutoff.AddDate(0, 0, 1), end) {
			return c, "近一年資料還沒抓齊"
		}
	}
	var fromDate, toDate string
	if oneYear && len(r.dists) > 0 {
		fromDate, toDate = day(cutoff), day(end)
	}
	mix := map[string]*DistMix{}
	for _, d := range r.dists {
		if oneYear && (d.Date <= fromDate || d.Date > toDate) {
			continue
		}
		mix[d.Date] = d.Mix
		c.Overseas = d.Overseas // 用期間內最新一次的規則
	}
	var maxYield, maxEq float64
	if !oneYear {
		var why string
		maxYield, maxEq, why = c.checkHistory(v, r, o, mix)
		if why != "" {
			return c, why
		}
	}

	recent, stockOnly, freq := r.planDividends(cutoff, end, oneYear)
	c.Freq = freq
	cash, yieldSum, split := 0.0, 0.0, false
	for _, d := range recent {
		if d.Mixed {
			return c, reasonPendingDetail
		}
		cash += d.Cash
		y, ok := d.Yield()
		if !ok {
			y = d.Cash / c.Price
		}
		yieldSum += y
		split = split || likelySplit(d.PreClose, c.Price)
	}
	if cash <= 0 {
		if oneYear {
			return c, "近一年沒有已除息的現金股利"
		}
		return c, "最近一年多沒有配息"
	}
	c.CurYield = cash / c.Price * 100
	if split {
		c.CurYield = yieldSum * 100
		c.Note = "近一年疑似股票分割，最近一年殖利率改用每次配息 ÷ 除息前股價"
	}

	// 配息來源：最近一年依金額加權的組成；二代健保：每一次配息有多少要算補充保費。
	var avg DistMix
	withMix := 0.0
	for _, d := range recent {
		if m := mix[d.Date]; m != nil {
			w := d.Cash
			avg.Dividend += m.Dividend * w
			avg.Interest += m.Interest * w
			avg.Equalization += m.Equalization * w
			avg.Capital += m.Capital * w
			avg.Other += m.Other * w
			withMix += w
		}
	}
	if withMix > 0 {
		avg.Dividend /= withMix
		avg.Interest /= withMix
		avg.Equalization /= withMix
		avg.Capital /= withMix
		avg.Other /= withMix
		c.Mix = &avg
	}
	for _, d := range recent {
		// 近一年有股票分割時，分割前的配息換算成現在的股數（跟殖利率的算法一致）
		k := 1.0
		if likelySplit(d.PreClose, c.Price) {
			k = c.Price / d.PreClose
		}
		p := payment{cash: d.Cash * k, subj: (d.Cash + parValue*d.Stock) * k}
		if c.Kind == "ETF" {
			m := mix[d.Date]
			if m == nil {
				m = c.Mix // 這一次沒有揭露就用平均；完全沒有資料就當作全部都要算
			}
			switch {
			case c.Overseas:
				p.subj = 0
			case m != nil:
				p.subj = p.cash * m.Subject() / 100
			}
		}
		p.raw = p.subj / k
		c.pays = append(c.pays, p)
	}
	c.pays = append(c.pays, stockOnly...)
	subj, paid := 0.0, 0.0
	for _, p := range c.pays {
		subj += p.subj
		paid += p.cash
	}
	c.Taxable = subj / paid
	if c.Kind == "ETF" && len(mix) == 0 {
		c.Note = joinNote(c.Note, "查不到配息來源，補充保費先當作全部都要算")
	}

	cur, eqNow := c.CurYield, 0.0
	if c.Mix != nil {
		eqNow = c.Mix.Equalization
	}
	if eqNow > 0.05 || maxEq > 0.05 {
		how := "目前設定把它算成收入"
		if !o.CountEq {
			cur *= 1 - eqNow/100
			how = "保守殖利率已扣掉這部分"
			if oneYear {
				how = "試算殖利率已扣掉這部分"
			}
		}
		detail := fmt.Sprintf("最近一年 %.0f%%", eqNow)
		if !oneYear {
			detail += fmt.Sprintf("、近 %d 年最高的一年 %.0f%%", o.Years, maxEq)
		}
		c.Note = joinNote(c.Note, "配息有一部分來自收益平準金（等於拿回本金）："+detail+"，"+how)
	}

	c.Est = cur
	if !oneYear {
		c.Est = math.Min(cur, c.MedYield)
		if maxYield > 2*c.MedYield || c.CurYield > 2*c.MedYield {
			c.Note = joinNote(c.Note, "有一年特別高（可能是一次性的配息），已改用中位數估算")
		}
		if c.TotalRet == nil {
			c.Note = joinNote(c.Note, "含息報酬算不出來（股價前後差兩倍以上，可能是股票分割，也可能是大跌），沒有套用「賺股息、賠價差」的檢查")
		}
	}

	c.lp = c.Est
	if o.NHI != nhiAvoid {
		c.lp = c.Est - nhiRate*c.Taxable*c.CurYield // 保費跟 holding 一樣用最近一年實際配息估
	}

	// 預估除息的下個月入帳。近一年模式即使有 12 筆也依各筆的月份和金額分配。
	if !oneYear && c.Freq >= 12 {
		for m := range c.Share {
			c.Share[m] = 1.0 / 12
		}
	} else {
		for _, d := range recent {
			c.Share[int(d.date.Month())%12] += d.Cash / cash
		}
	}
	for m, s := range c.Share {
		if s > 0 {
			c.Months = append(c.Months, m+1)
		}
	}
	return c, ""
}

// totalReturn 算從 firstY 年第一次除息前買進、一路抱到現在的含息報酬（%）。
// 領到的現金不再投入；配股（包括只有除權的）會讓股數變多。前後兩次除息前股價差兩倍以上（多半是股票分割）時算不出來，回傳 nil。
func totalReturn(divs []Div, firstY int, end time.Time, price float64) *float64 {
	start := -1
	for i, d := range divs {
		if d.date.Year() >= firstY && !d.date.After(end) {
			start = i
			break
		}
	}
	if start < 0 || divs[start].PreClose <= 0 {
		return nil
	}
	base, prev := divs[start].PreClose, divs[start].PreClose
	shares, cash := 1.0, 0.0
	for _, d := range divs[start:] {
		if d.date.After(end) {
			break
		}
		if d.PreClose > 0 {
			if prev/d.PreClose > 2.2 || d.PreClose/prev > 2.2 {
				return nil
			}
			prev = d.PreClose
		}
		cash += d.Cash * shares
		shares *= 1 + d.Stock
		prev /= 1 + d.Stock // 配股後股價本來就會等比例變低，不是分割
	}
	if prev/price > 2.2 || price/prev > 2.2 {
		return nil
	}
	tr := ((price*shares+cash)/base - 1) * 100
	return &tr
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + "；" + b
}

// median 回傳中位數（xs 不能是空的，也不會被改動）。
func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	n := len(s)
	return (s[(n-1)/2] + s[n/2]) / 2
}

func sum(xs []float64) float64 {
	t := 0.0
	for _, x := range xs {
		t += x
	}
	return t
}

// payFreq 從配息日期之間的間隔（取中位數，不受某次提早或延後影響）估計一年配幾次。
func payFreq(dates []time.Time) int {
	if len(dates) < 2 {
		return 1
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i].Before(dates[j]) })
	gaps := make([]float64, 0, len(dates)-1)
	for i := 1; i < len(dates); i++ {
		if g := dates[i].Sub(dates[i-1]).Hours() / 24; g > 0 {
			gaps = append(gaps, g)
		}
	}
	if len(gaps) == 0 {
		return 1
	}
	per := 365 / median(gaps)
	best, bestDiff := 1, math.Inf(1)
	for _, f := range []int{1, 2, 3, 4, 6, 12} {
		if d := math.Abs(math.Log(per / float64(f))); d < bestDiff {
			best, bestDiff = f, d
		}
	}
	return best
}

// solve 把占比不到 1% 的非必選零頭拿掉再算一次（每輪至少少一檔，最多 30 輪），買起來比較單純；
// 拿掉後湊不出來就用上一輪的結果。回傳實際用到的標的清單和各檔金額；湊不到時金額是 nil。
func solve(pool []Candidate, o PlanOpts, spread int) ([]Candidate, []float64) {
	y := allocatePlan(pool, o, spread)
	for round := 0; round < 30 && y != nil; round++ {
		cutoff := sum(y) * 0.01
		drop := func(j int, v float64) bool {
			return v > 1e-9 && v < cutoff && o.Required[pool[j].Code] == 0
		}
		remove := 0
		for j, v := range y {
			if drop(j, v) {
				remove++
			}
		}
		if remove == 0 {
			break
		}
		keep := make([]Candidate, 0, len(pool)-remove)
		for j, v := range y {
			if v > 1e-9 && !drop(j, v) {
				keep = append(keep, pool[j])
			}
		}
		// 沒被選到的也留著，拿掉零頭之後可能要改用它們
		for j, v := range y {
			if v <= 1e-9 {
				keep = append(keep, pool[j])
			}
		}
		y2 := allocatePlan(keep, o, spread)
		if y2 == nil {
			break
		}
		pool, y = keep, y2
	}
	return pool, y
}

type holdingFloor struct {
	index  int
	amount float64 // 每元月領目標所需的最低投入金額
}

func allocatePlan(pool []Candidate, o PlanOpts, spread int) []float64 {
	caps := capsFor(pool, o)
	if len(o.Required) == 0 {
		return allocate(pool, o.EveryMonth, spread, caps)
	}
	if spread < 1 || spread > len(pool) || o.Monthly <= 0 {
		return nil
	}
	floors := make([]holdingFloor, 0, len(o.Required))
	for j, c := range pool {
		if shares := o.Required[c.Code]; shares > 0 {
			amount := float64(shares) * c.Price / o.Monthly
			if amount <= 0 || caps != nil && amount > caps[j] {
				return nil
			}
			floors = append(floors, holdingFloor{j, amount})
		}
	}
	if len(floors) != len(o.Required) {
		return nil // 有必選股不在候選池裡
	}
	amounts, _, _ := solveDual(pool, o.EveryMonth, spread, caps, floors...)
	return amounts
}

// allocate 找出本金最少的配法：每個月（everyMonth 時是 12 個月的每一個月，否則是全年平均每月）至少領到 1 元，
// 每一檔最多占投入總額的 1/spread；caps 不是 nil 時，第 j 檔最多投入 caps[j]（無限大表示不限）。
// 回傳各檔要投入多少（以「每月目標 1 元」為單位，乘上每月目標就是元）；湊不到時回傳 nil。
func allocate(cands []Candidate, everyMonth bool, spread int, caps []float64) []float64 {
	if spread < 1 || spread > len(cands) {
		return nil
	}
	if !everyMonth {
		return allocateAverage(cands, spread, caps)
	}
	if len(cands) > 32 {
		return allocateMonthly(cands, spread, caps)
	}
	return allocateLP(cands, true, spread, caps)
}

func allocateLP(cands []Candidate, everyMonth bool, spread int, caps []float64) []float64 {
	amounts, _, _ := solveDual(cands, everyMonth, spread, caps)
	return amounts
}

// 「本金最少、收入至少多少」直接用單形法解要兩階段；它的對偶問題原點就可行，
// 解完後對偶問題每一條限制的影子價格，剛好就是原問題各檔要投入的金額。
func solveDual(cands []Candidate, everyMonth bool, spread int, caps []float64, floors ...holdingFloor) ([]float64, []float64, float64) {
	n := len(cands)
	months := 1
	if everyMonth {
		months = 12
	}
	var capped []int
	for j := range cands {
		if caps != nil && !math.IsInf(caps[j], 1) {
			capped = append(capped, j)
		}
	}
	// 對偶變數依序為每月收入、投入上限、必選股下限、分散限制（spread > 1 時）。
	// 對偶限制（每一檔一條）：Σ_m 收入率·λ_m − μ_j + δ_j + Σ_i ν_i/spread − ν_j ≤ 1
	spreadStart := months + len(capped) + len(floors)
	nv := spreadStart
	if spread > 1 {
		nv += n
	}
	A := make([][]float64, n)
	matrix := make([]float64, n*nv)
	b := make([]float64, n)
	for j, c := range cands {
		row := matrix[j*nv : (j+1)*nv]
		for m := 0; m < months; m++ {
			if everyMonth {
				row[m] = c.lp / 100 * c.Share[m]
			} else {
				row[m] = c.lp / 100 / 12
			}
		}
		if spread > 1 {
			for i := 0; i < n; i++ {
				row[spreadStart+i] = 1 / float64(spread)
			}
			row[spreadStart+j] -= 1
		}
		A[j], b[j] = row, 1
	}
	obj := make([]float64, nv)
	for m := 0; m < months; m++ {
		obj[m] = 1
	}
	for k, j := range capped {
		A[j][months+k] = -1
		obj[months+k] = -caps[j]
	}
	for k, floor := range floors {
		col := months + len(capped) + k
		A[floor.index][col] = 1
		obj[col] = floor.amount
	}
	z, y := simplex(A, b, obj)
	if y == nil {
		return nil, nil, 0
	}
	for j := range y {
		y[j] = max(y[j], 0) // 去掉浮點誤差造成的 -0.0000000001
	}
	return y, z[:months], sum(z[spreadStart:]) / float64(spread)
}

// simplex 解「最大化 c·z，限制 A z ≤ b、z ≥ 0」，b 都要 ≥ 0（原點可行）。
// 直接更新傳入的 A、b、c，欄位只存非基底變數。用 Bland 規則選進出變數，避免退化時繞圈。
// 回傳最佳解 z 和每一條限制的影子價格（對偶解）；無界時都回傳 nil。
func simplex(A [][]float64, b, c []float64) ([]float64, []float64) {
	m, n := len(A), len(c)
	columns := make([]int, n)
	for j := range columns {
		columns[j] = j
	}
	basis := make([]int, m)
	for i := range basis {
		basis[i] = n + i
	}
	const eps = 1e-11
	for iter := 0; ; iter++ {
		if iter == 20000 { // 轉了 2 萬次還沒收斂：不要把半途的結果當成答案
			return nil, nil
		}
		col := -1
		for j, gain := range c {
			if gain > eps && (col < 0 || columns[j] < columns[col]) {
				col = j
			}
		}
		if col < 0 {
			break
		}
		row, best := -1, 0.0
		for i := 0; i < m; i++ {
			if A[i][col] <= eps {
				continue
			}
			r := b[i] / A[i][col]
			if row < 0 || r < best-eps || (r <= best+eps && basis[i] < basis[row]) {
				row, best = i, r
			}
		}
		if row < 0 {
			return nil, nil
		}
		// 把離開基底的變數放回同一欄，省去另建單位矩陣和複製整張表。
		pivot := A[row]
		pv := pivot[col]
		pivot[col] = 1
		b[row] /= pv
		for j := range pivot {
			pivot[j] /= pv
		}
		for i, line := range A {
			f := line[col]
			if i == row || f == 0 {
				continue
			}
			b[i] -= f * b[row]
			line[col] = 0
			for j, x := range pivot {
				line[j] -= f * x
			}
		}
		gain := c[col]
		c[col] = 0
		for j, x := range pivot {
			c[j] -= gain * x
		}
		basis[row], columns[col] = columns[col], basis[row]
	}
	z := make([]float64, n)
	for i, bv := range basis {
		if bv < n {
			z[bv] = b[i]
		}
	}
	dual := make([]float64, m)
	for j, id := range columns {
		if id >= n {
			dual[id-n] = -c[j]
		}
	}
	return z, dual
}
