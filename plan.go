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
//   - 扣掉：買得不多、壓得住（或只超過一點）的標的改成每一筆都壓在 2 萬以下、不扣保費（capSmall，比較省本金）；其他的假設每一筆都會被扣，
//     用扣完的殖利率配置，保費算在那一筆入帳的月份；實際上小筆的不會扣，領到的會比目標多一點
//   - 避開：限制每一檔的股數，讓每一筆要算補充保費的金額都不到 2 萬元（以最近一年的實際配息估算）
//
// 配置：先用線性規劃找出本金最少、每檔不超過 1/K 的金額（占比不到 1% 的零頭，拿掉後本金多不到 0.1% 就拿掉），
// 再換成整數股（shares.go）：至少 K 檔，每一檔少買一股後（只買一股時就是這一股）不超過實際本金的 1/K。
// 換候選池、壓 2 萬得到的幾個連續解都換成整數股，取本金最少的（連續解便宜，整數股不一定便宜）。
//   平均每月：全年領的錢 ÷ 12 要達到目標
//   每個月都要入帳：12 個月每個月預估入帳都要達到目標
//     （入帳月份：ETF 用集保公布的發放日，股票以除息月份的下一個月估算）

import (
	"cmp"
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
	Spread     int             `json:"spread"`             // 至少分散幾檔：每一檔少買一股後（只買一股時就是這一股）最多占 1/Spread
	KeepLoss   bool            `json:"keepLoss"`           // 含息報酬是負的也列入
	KeepUneven bool            `json:"keepUneven"`         // 配息忽高忽低的也列入
	CountEq    bool            `json:"countEq"`            // 收益平準金也算收入
	NHI        string          `json:"nhi"`                // nhiDeduct / nhiAvoid
	Exclude    map[string]bool `json:"-"`                  // 使用者排除的代號
	Required   map[string]int  `json:"required,omitempty"` // 必選代號及最低持股股數
}

// payment 是最近一年的一次配息（每股）。
type payment struct {
	cash  float64 // 現金（元）
	subj  float64 // 要算二代健保補充保費的部分（元）
	raw   float64 // 同上，但沒有換算股票分割：壓 2 萬時用這個，大跌被誤認成分割時也壓得住
	month int     // 入帳月份（0–11），補充保費在這個月扣；-1 表示平均分到 12 個月（多年模式的月配）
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

	pays      []payment   // 最近一年每一次配息
	subjShare [12]float64 // 要算補充保費的部分在各月份入帳的比例
	lp        float64     // 配置時用的殖利率（%）：選「扣掉補充保費」時已經先扣掉（壓在 2 萬以下的不扣）
	premShift [12]float64 // 扣保費時，把 lp 依現金比例攤到各月的保費，移到實際扣保費的月份（見 setLP）
	capped    bool        // 每一筆都壓在 2 萬以下：最多買 maxShares 股、不扣保費（避開補充保費時每一檔都是，扣保費時見 capSmall）
}

// Holding 是規劃結果裡的一檔。
type Holding struct {
	Candidate
	Shares  int         `json:"shares"`
	Cost    float64     `json:"cost"`
	Weight  float64     `json:"weight"`  // 占本金 %
	Annual  float64     `json:"annual"`  // 預估一年領多少（元，還沒扣補充保費）
	Premium float64     `json:"premium"` // 預估一年被扣的二代健保補充保費（元）
	MaxPay  float64     `json:"maxPay"`  // 預估單次最多入帳多少（元）
	MaxSubj float64     `json:"maxSubj"` // 其中要算補充保費的部分（元），不到 2 萬就不扣
	ByMonth [12]float64 `json:"byMonth"` // 各月份預估入帳：保費從那一筆入帳的月份扣（網頁的月份圖逐檔列出）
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
	ByMonth  [12]float64 `json:"byMonth"` // 各月份預估入帳（補充保費從那一筆入帳的月份扣）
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
	Candidates    []Candidate   `json:"candidates"`            // 全部符合條件的，試算殖利率高到低（網頁用的 planResponse 只留前幾檔）
	Matched       int           `json:"matched,omitempty"`     // 符合條件的檔數（planResponse 截短 Candidates 前記下）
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
	payers := make([]int, 0, len(cands))
	for m := 0; m < 12; m++ {
		payers = payers[:0] // 只排這個月有入帳的，不必每個月都把全部候選排一次
		for _, i := range order {
			if cands[i].monthRate(m, true) > 0 {
				payers = append(payers, i)
			}
		}
		slices.SortStableFunc(payers, func(a, b int) int {
			return cmp.Compare(cands[b].monthRate(m, true), cands[a].monthRate(m, true))
		})
		for _, i := range payers[:min(15, len(payers))] {
			if c := cands[i]; !in[c.Code] {
				in[c.Code] = true
				pool = append(pool, c)
			}
		}
	}
	return pool
}

// addSteadyPayers 在每個月都要入帳時，再加上入帳最少的那個月也領最多的前 15 檔（池裡還沒有的）：
// 月配的每個月都只入帳一點，單看任何一個月都排不進前 15 名，分散檔數多時卻常常是補齊各月份最便宜的選擇。
// 回傳新的切片，不改動 pool。
func addSteadyPayers(pool, cands []Candidate, o PlanOpts) []Candidate {
	if !o.EveryMonth || len(pool) >= len(cands) {
		return pool
	}
	least := make([]float64, len(cands))
	for i := range cands {
		least[i] = math.Inf(1)
		for m := range 12 {
			least[i] = min(least[i], cands[i].monthRate(m, true))
		}
	}
	in := make(map[string]bool, len(pool))
	for _, c := range pool {
		in[c.Code] = true
	}
	idx := yieldOrder(cands)
	slices.SortStableFunc(idx, func(a, b int) int { return cmp.Compare(least[b], least[a]) })
	out := slices.Clip(pool)
	for _, i := range idx[:min(15, len(idx))] {
		if least[i] > 0 && !in[cands[i].Code] {
			out = append(out, cands[i])
		}
	}
	return out
}

// planCache 存一組設定的篩選結果、每個分散檔數的連續解，以及依分散檔數和月領目標存的 allocation 和整數股結果。
type planCache struct {
	base      Plan
	pool      []Candidate
	narrow    []Candidate           // 還沒加 addSteadyPayers 的候選池
	solutions map[int]choices       // 依分散檔數存的連續解（扣保費時沒有個別上限，跟月領目標無關，見 scaleFree）
	targets   map[targetKey]choices // allocation 的結果（capSmall 和避開保費的股數上限都跟月領目標有關）
	rounds    map[targetKey]rounding
}

// planSlots 是同一份 View 最多留幾組設定的快取：來回切換設定、算 AutoCapital（取消必選）時都不必重算。
// 滿了就拿掉最久沒用到的那一份（v.planOrder），這次請求用到的不會被自己算 AutoCapital 時擠掉。
const planSlots = 8

// targetSlots 是每份設定大約留幾組依月領目標算的結果（分散檔數 × 月領目標，見 remember）：一次請求最多用到
// 6 個分散檔數（自己和比較表），所以大約是最近三個月領目標，改分散檔數、改回這幾個目標都不必重算。
const targetSlots = 18

type targetKey struct {
	k       int
	monthly float64
}

// rounding 是 rounded 的結果：整數股組合和它用的候選池大小。
type rounding struct {
	p    portfolio
	pool int
}

// remember 存進依分散檔數和月領目標的快取。滿了 targetSlots 組就拿掉其他月領目標的、同一個目標的留著：
// 這次請求剛算好的分散檔數不會被自己後面的比較表擠掉（分散檔數最多 30，同一個目標最多也只有 30 組）。
func remember[V any](m map[targetKey]V, key targetKey, v V) {
	if len(m) >= targetSlots {
		maps.DeleteFunc(m, func(k targetKey, _ V) bool { return k.monthly != key.monthly })
	}
	m[key] = v
}

// solution 是一個連續解（金額以「每月目標 1 元」為單位）。
type solution struct {
	pool    []Candidate // 從哪個候選池解出來的
	used    []Candidate
	amounts []float64 // 湊不到時是 nil
}

// choices 是分散 k 檔時要比較的連續解：第一個是連續解本金最少的（都湊不到時只有它，buildPlan 用它說明原因），
// 其他的（另一個候選池、壓 2 萬之前的解）換成整數股時也要比，見 rounded。
type choices struct {
	monthly float64 // 算的時候的月領目標（scaleFree 時其他目標也能用）
	list    []solution
}

// add 把湊得出來的 s 加進去：連續解比第一個便宜（first 時一樣也算）就排到最前面，原本的留著換整數股時比。
func (c *choices) add(s solution, first bool) {
	switch {
	case s.amounts == nil:
	case len(c.list) == 0 || c.list[0].amounts == nil:
		c.list = []solution{s}
	case sum(s.amounts) < sum(c.list[0].amounts) || first && sum(s.amounts) == sum(c.list[0].amounts):
		c.list = append([]solution{s}, c.list...)
	default:
		c.list = append(c.list, s)
	}
}

// planKey 是篩選和配置結果所依據的設定：只有 Monthly（連續解可縮放，見 scaleFree）和 Spread（解依分散檔數分開存）不算。
// 新增的設定預設就會算進去，忘了處理只是多算一次，不會拿到別的設定的結果。
// %#v 會依 key 排序印出 map，代號也會加上引號，不同的設定不會印成一樣。
func (o PlanOpts) planKey() string {
	o.Monthly, o.Spread = 0, 0
	if len(o.Exclude) == 0 {
		o.Exclude = nil
	}
	if len(o.Required) == 0 {
		o.Required = nil
	}
	return fmt.Sprintf("%#v", o)
}

// scaleFree：沒有以元計的個別上下限（避開補充保費的股數上限、必選股的最低股數）時，
// 連續解（以「每月目標 1 元」為單位）跟月領目標無關，改目標只要等比例縮放。
func (o PlanOpts) scaleFree() bool {
	return o.NHI != nhiAvoid && len(o.Required) == 0
}

// payable 判斷候選池是不是每一期都有會配息的標的：每個月都要入帳時看 12 個月，否則看全年。
// 不限股數時，只要每一期都有人配，各檔等額買夠多就一定湊得出來；所以這時候湊不出來，一定是股數上限造成的。
func payable(pool []Candidate, everyMonth bool) bool {
	for m := range periods(everyMonth) {
		if !slices.ContainsFunc(pool, func(c Candidate) bool { return c.monthRate(m, everyMonth) > 0 }) {
			return false
		}
	}
	return true
}

// planFor 回傳這組設定的快取，沒有時篩選一次；滿了 planSlots 份就拿掉最久沒用到的。呼叫端要持有 v.planMu。
func (v *View) planFor(o PlanOpts) *planCache {
	key := o.planKey()
	if cache := v.planning[key]; cache != nil {
		if i := slices.Index(v.planOrder, key); i >= 0 {
			v.planOrder = append(slices.Delete(v.planOrder, i, i+1), key) // 用到的移到最後
		}
		return cache
	}
	if v.planning == nil {
		v.planning, v.planOrder = make(map[string]*planCache, planSlots), nil
	}
	if len(v.planning) >= planSlots && len(v.planOrder) > 0 {
		delete(v.planning, v.planOrder[0])
		v.planOrder = v.planOrder[1:]
	}
	cache := screenCandidates(v, o)
	v.planning[key] = cache
	v.planOrder = append(v.planOrder, key)
	return cache
}

// evalOpts 是逐檔試算（evalCandidate）只看的兩項設定，也是試算結果的快取鍵（見 evaluated）。
// 其他設定（類型、入帳方式、補充保費、排除、必選、篩選勾選）改變時不必重算每一檔，只要重新過濾。
type evalOpts struct {
	Years   int
	CountEq bool
}

// evaluated 回傳第 i 列的試算結果：同一組 evalOpts 只算一次，配置用殖利率再依補充保費的處理方式算。
func (v *View) evaluated(i int, o PlanOpts) (Candidate, string) {
	e := &v.evals
	if key := (evalOpts{o.Years, o.CountEq}); e.rows == nil || e.key != key {
		e.key, e.rows = key, make([]evaluation, len(v.Rows))
	}
	x := &e.rows[i]
	if !x.done {
		x.c, x.why = evalCandidate(v, &v.Rows[i], e.key)
		x.done = true
	}
	c := x.c
	c.setLP(o.NHI)
	return c, x.why
}

// setLP 算配置用的殖利率：選「扣掉補充保費」時先扣掉（保費跟 holding 一樣用最近一年實際配息估，假設每一筆都要扣）。
// lp × Share 會把保費依現金比例攤到各月；各筆要算保費的比例不同時（例如 ETF 有一次全是股利、其他是資本利得，
// 或有一次另外配股），premShift 把它移到實際扣保費的月份，每個月都要入帳時那個月才不會不夠。
// nhi 是 nhiAvoid 時改成每一筆都壓在 2 萬以下（capped），不必扣保費。
func (c *Candidate) setLP(nhi string) {
	c.lp, c.premShift, c.capped = c.Est, [12]float64{}, nhi == nhiAvoid
	if c.capped {
		return
	}
	prem := nhiRate * c.Taxable * c.CurYield
	c.lp = c.Est - prem
	var shift [12]float64
	moved := false
	for m := range shift {
		d := c.Share[m] - c.subjShare[m]
		shift[m] = prem / 100 * d
		moved = moved || math.Abs(d) > 1e-9
	}
	if moved {
		c.premShift = shift
	}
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
		c, why := v.evaluated(i, o)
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
	p.Candidates = byEst(p.Candidates)

	if len(blocked) > 0 {
		var messages []string
		for _, code := range slices.Sorted(maps.Keys(blocked)) {
			messages = append(messages, code+" "+blocked[code])
		}
		p.Warn = "必選股未能納入，請調整設定或解除必選。" + strings.Join(messages, "。")
	}
	return newPlanCache(p)
}

// byEst 依試算殖利率由高到低排列，同值保留原本的順序。
// Candidate 有三百多位元組，直接排序會一直搬動整個結構：先排索引，再依序複製一次。
func byEst(cands []Candidate) []Candidate {
	if len(cands) < 2 {
		return cands
	}
	order := make([]int, len(cands))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int { return cmp.Compare(cands[j].Est, cands[i].Est) })
	sorted := make([]Candidate, len(cands))
	for k, i := range order {
		sorted[k] = cands[i]
	}
	return sorted
}

func newPlanCache(p Plan) *planCache {
	narrow := planCandidates(p.Candidates, p.PlanOpts, planPool)
	return &planCache{base: p, pool: addSteadyPayers(narrow, p.Candidates, p.PlanOpts), narrow: narrow,
		solutions: make(map[int]choices), targets: make(map[targetKey]choices), rounds: make(map[targetKey]rounding)}
}

// allocation 是分散 k 檔時要比較的連續解，依分散檔數和月領目標存起來（避開保費時 solutions 每個分散檔數只留一個目標，
// 改回之前的目標靠這裡才不必重解）。扣保費時每一個都再用 capSmall 把壓得住的改成壓在 2 萬以下，
// 原本的和中間每一步也留著（連續解便宜，整數股不一定便宜）。
func (cache *planCache) allocation(o PlanOpts, k int) choices {
	key := targetKey{k, o.Monthly}
	if got, ok := cache.targets[key]; ok {
		return got
	}
	c := cache.solved(o, k)
	if o.NHI != nhiAvoid && c.list[0].amounts != nil {
		out := choices{monthly: o.Monthly, list: slices.Clone(c.list)}
		for _, s := range c.list {
			for _, t := range capSmall(s, o, k) {
				out.add(t, false)
			}
		}
		c = out
	}
	remember(cache.targets, key, c)
	return c
}

func (cache *planCache) solved(o PlanOpts, k int) choices {
	if c, ok := cache.solutions[k]; ok && (c.monthly == o.Monthly || o.scaleFree()) {
		return c
	}
	solveIn := func(pool []Candidate) solution {
		used, y := solve(pool, o, k)
		return solution{pool: pool, used: used, amounts: y}
	}
	c := choices{monthly: o.Monthly, list: []solution{solveIn(cache.pool)}}
	// 加進月配的標的後，線性規劃可能換到另一個解，拿掉零頭（最多多 0.1%）後反而比原本的池子貴：這時也解原本的池子。
	if s := c.list[0]; s.amounts != nil && len(s.used) < len(s.pool) && len(cache.narrow) < len(s.pool) && usesOutside(s.used, s.amounts, cache.narrow) {
		c.add(solveIn(cache.narrow), true)
	}
	// 避開補充保費時每檔都有股數上限，目標一高就得分散到很多檔：湊不到就改從三倍大的候選池挑，還是湊不到才用全部候選。
	// 每個月都要入帳時，用掉候選池一半以上的標的也重挑（池子多半不夠，只好塞進收入率差的）；
	// 只看平均時池子本來就是殖利率最高的那些，不必重挑。
	all := cache.base.Candidates
	if s := c.list[0]; o.NHI == nhiAvoid && len(s.pool) < len(all) && (s.amounts == nil || o.EveryMonth && 2*holdings(s.amounts) > len(s.pool)) {
		bigger := solveIn(addSteadyPayers(planCandidates(all, o, 3*planPool), all, o))
		c.add(bigger, false)
		if c.list[0].amounts == nil {
			if len(bigger.pool) < len(all) { // 候選不到三倍大時已經是全部，不必再解一次
				bigger = solveIn(all)
			}
			c.list = []solution{bigger}
		}
	}
	cache.solutions[k] = c
	return c
}

// capSmall 用在扣保費時：解出來投入金額壓得住 2 萬的標的（包括沒買的），改成每一筆都壓在 2 萬以下
// （最多買 maxShares 股、不扣保費，收入率比較高）再解一次；原本的解照樣可行，所以連續解不會更貴
// （拿掉零頭最多多 0.1%，所以還是要比），又有新的壓得住、解出來也比較便宜就重複。沒有新的、或解出來沒有比較便宜時，
// 再試只超過上限一點、壓到上限後一年領的不比現在少的（解不一定更便宜），採用了就再回頭找壓得住的。
// 目標不高時多半全部都壓得住，目標高時大的那幾檔扣保費、其他壓在 2 萬以下。最後還有超過 2 萬的，再試全部都壓：
// 收入率最高的那檔壓到上限、不足的用別檔補，有時候比它扣保費買滿便宜。
// 一股的配息就超過 2 萬的（maxShares 是 0）和必選股數超過上限的（壓了一定湊不到）不壓，不用算保費的（-1）不必壓。
// 回傳每一次變便宜的連續解（只便宜浮點誤差的也算），和沒有變便宜、但最多只貴 0.1%（pruneTolerance）的：
// 連續解差不多時，換成整數股哪個便宜不一定，所以每一個都要比。
func capSmall(s solution, o PlanOpts, k int) []solution {
	capped := make(map[string]bool, len(s.pool))
	var steps []solution
	// try 把 fits 的標的也改成壓在 2 萬以下再解一次，連續解變便宜才採用。沒採用的不還原：之後的 near、under
	// 和最後全部都壓的那一步都當成已經壓了（跟還原比，結果幾乎都一樣）。
	try := func(fits func(c *Candidate, amount float64, n int) bool) bool {
		amount := make(map[string]float64, len(s.used))
		for i, c := range s.used {
			amount[c.Code] = s.amounts[i]
		}
		mix := slices.Clone(s.pool)
		grew := false
		for i := range mix {
			c := &mix[i]
			if n := c.maxShares(); !capped[c.Code] && n > 0 && o.Required[c.Code] <= n && fits(c, amount[c.Code], n) {
				capped[c.Code], grew = true, true
			}
			if capped[c.Code] {
				c.setLP(nhiAvoid)
			}
		}
		if !grew {
			return false
		}
		used, y := solve(mix, o, k)
		if y == nil || sum(y) > sum(s.amounts)*(1+pruneTolerance) {
			return false
		}
		// 一樣便宜或只貴一點的不採用，但也換整數股比：near 之後全部都壓常常一樣便宜，整數股卻比較便宜
		next := solution{pool: s.pool, used: used, amounts: y}
		steps = append(steps, next)
		if sum(y) >= sum(s.amounts) {
			return false
		}
		s = next
		return true
	}
	under := func(c *Candidate, a float64, n int) bool { return a <= float64(n)*c.Price/o.Monthly }
	// 稍微超過的：壓到上限、不扣保費後，這一檔一年領的不比現在少
	near := func(c *Candidate, a float64, n int) bool {
		limit := float64(n) * c.Price / o.Monthly
		return a > limit && a*c.lp <= limit*c.Est
	}
	for try(under) || try(near) {
	}
	try(func(*Candidate, float64, int) bool { return true })
	return steps
}

// rounded 是分散 k 檔時的整數股組合和它用的候選池大小；湊不出來時本金是 0。
// allocation 留下的每一個連續解都換成整數股，取本金最少的：目標很低、每檔只買幾股時，
// 連續解便宜一點的反而可能貴很多。本金一樣時用前面的。結果依分散檔數和月領目標存起來，
// 回傳的 Holdings 是複本（buildPlan 會填占比、重新排序）。
func (cache *planCache) rounded(o PlanOpts, k int) (portfolio, int) {
	key := targetKey{k, o.Monthly}
	r, ok := cache.rounds[key]
	if !ok {
		for i, s := range cache.allocation(o, k).list {
			p := roundPortfolio(s.used, s.amounts, o, k)
			if i == 0 || len(p.Holdings) > 0 && (len(r.p.Holdings) == 0 || p.Capital < r.p.Capital) {
				r = rounding{p, len(s.pool)}
			}
		}
		remember(cache.rounds, key, r)
	}
	p := r.p
	p.Holdings = slices.Clone(p.Holdings)
	return p, r.pool
}

func buildPlan(v *View, o PlanOpts) *Plan {
	v.planMu.Lock()
	defer v.planMu.Unlock()
	cache := v.planFor(o)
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
	s := cache.allocation(o, k).list[0]
	p.Pool = len(s.pool)
	if s.amounts == nil {
		switch {
		case o.NHI == nhiAvoid && payable(s.used, o.EveryMonth):
			p.Warn = fmt.Sprintf("每筆壓在 2 萬以下時，無法同時達到每月 %.0f 元和持股條件。請調低目標、減少必選股數或改選「扣掉補充保費」。", o.Monthly)
		case o.EveryMonth:
			p.Warn = "這些標的湊不出每個月都有入帳的組合，改用「平均每月」試試"
		default:
			p.Warn = "算不出來，試試放寬條件"
		}
		return &p
	}
	p.portfolio, p.Pool = cache.rounded(o, k)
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
		// 取消必選後用一般候選池，讓比較基準和手動解除全部必選時相同。
		auto := o
		auto.Required = nil
		other, _ := v.planFor(auto).rounded(auto, k)
		p.AutoCapital = other.Capital
	}

	// 比較表和明細都用實際股數計算本金。
	p.Compare = append(p.Compare, SpreadCost{k, p.Capital})
	for _, n := range []int{1, 3, 5, 10, 20} {
		if n == k || n > len(cache.pool) {
			continue
		}
		if other, _ := cache.rounded(o, n); other.Capital > 0 {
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
	for m, s := range c.Share {
		h.ByMonth[m] = h.Annual * s
	}
	// 每次入帳和補充保費用最近一年實際的配息算（年領用保守估計，保費寧可多估）；保費從那一筆入帳的月份扣
	n := float64(shares)
	for _, p := range c.pays {
		h.MaxPay = max(h.MaxPay, n*p.cash)
		subj := n * p.subj
		h.MaxSubj = max(h.MaxSubj, subj)
		if subj >= nhiThreshold {
			fee := subj * nhiRate
			h.Premium += fee
			if p.month < 0 {
				for m := range h.ByMonth {
					h.ByMonth[m] -= fee / 12
				}
			} else {
				h.ByMonth[p.month] -= fee
			}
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
	// 跟 holding() 用同樣的浮點乘法判斷：m 剛好是 2 萬的 n 分之一時，ceil 算出的 n 乘回去會等於 2 萬
	n := int(math.Ceil(nhiThreshold/m)) - 1
	for n > 0 && float64(n)*m >= nhiThreshold {
		n--
	}
	return n
}

// underCap：這一檔每一筆都要壓在 2 萬以下。避開補充保費時每一檔都是，扣保費時看 capSmall 有沒有把它改成壓 2 萬。
func (c *Candidate) underCap(o PlanOpts) bool {
	return c.capped || o.NHI == nhiAvoid
}

// capsFor 是每一檔最多能投入多少（以「每月目標 1 元」為單位）：壓在 2 萬以下的（underCap）以 maxShares 為限，
// 其他不限（無限大）；沒有一檔壓 2 萬時回傳 nil。
func capsFor(pool []Candidate, o PlanOpts) []float64 {
	if !slices.ContainsFunc(pool, func(c Candidate) bool { return c.underCap(o) }) {
		return nil
	}
	caps := make([]float64, len(pool))
	for j, c := range pool {
		if n := c.maxShares(); !c.underCap(o) || n < 0 {
			caps[j] = math.Inf(1)
		} else {
			caps[j] = float64(n) * c.Price / o.Monthly
		}
	}
	return caps
}

// checkHistory 只供多年模式使用。回傳最高的年度殖利率與平準金占比，供提示使用。
func (c *Candidate) checkHistory(v *View, r *ViewRow, o evalOpts) (maxYield, maxEq float64, why string) {
	lastY := v.end.Year() - 1
	firstY := lastY - o.Years + 1
	if !v.coversYears(r, firstY, lastY) {
		return 0, 0, "歷年資料還沒抓齊"
	}

	// 投信有揭露組成時，預設從每一年的殖利率扣掉收益平準金。
	eqCash, eqYield := map[int]float64{}, map[int]float64{}
	if len(r.dists) > 0 {
		for _, d := range r.divs {
			if m := r.mixOn(d.Date); m != nil && d.Cash > 0 {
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
// 近一年模式保留期間內每一筆，多年模式則以最近幾次的配息頻率推算一年筆數。
func (r *ViewRow) planDividends(cutoff, end time.Time, oneYear bool) (recent []Div, stockOnly []payment, freq int) {
	freqFrom := end.AddDate(-3, 0, 0)
	var dates, stockDates []time.Time
	for _, d := range r.divs {
		if d.date.After(end) {
			continue
		}
		if !oneYear && d.date.After(freqFrom) {
			if d.Cash > 0 {
				dates = append(dates, d.date)
			} else if d.Stock > 0 {
				stockDates = append(stockDates, d.date)
			}
		}
		if !d.date.After(cutoff) {
			continue
		}
		switch {
		case d.Cash > 0 || oneYear && d.Mixed: // 尚未拆出現金的權息留給後續檢查
			recent = append(recent, d)
		case d.Stock > 0:
			s := parValue * d.Stock
			stockOnly = append(stockOnly, payment{subj: s, raw: s, month: r.payMonth(d)})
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
	// 只配股（另一天除權）的通常一年一次，用它自己的頻率挑，不跟著現金股利的筆數，才不會一年算兩次。
	freq = payFreq(dates)
	return recent[max(0, len(recent)-freq):], stockOnly[max(0, len(stockOnly)-payFreq(stockDates)):], freq
}

// evalCandidate 依選定的配息期間試算一檔標的，不符合時回傳原因。
func evalCandidate(v *View, r *ViewRow, o evalOpts) (Candidate, string) {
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
		cutoff = yearsBack(end, 1)
		if !v.coversWindow(r, cutoff.AddDate(0, 0, 1), end) {
			return c, "近一年資料還沒抓齊"
		}
	}
	var fromDate, toDate string
	if oneYear && len(r.dists) > 0 {
		fromDate, toDate = day(cutoff), day(end)
	}
	for _, d := range r.dists {
		if oneYear && (d.Date <= fromDate || d.Date > toDate) {
			continue
		}
		c.Overseas = d.Overseas // 用期間內最新一次的規則
	}
	var maxYield, maxEq float64
	if !oneYear {
		var why string
		maxYield, maxEq, why = c.checkHistory(v, r, o)
		if why != "" {
			return c, why
		}
	}

	recent, stockOnly, freq := r.planDividends(cutoff, end, oneYear)
	c.Freq = freq
	// 近一年有股票分割時，分割前的配息換算成現在的股數（乘上現價 ÷ 除息前股價）。
	// 殖利率、配息組成、入帳月份和補充保費都用換算後的金額，線性規劃和最後驗算才會一致。
	scale := make([]float64, len(recent))
	cash, split := 0.0, false
	for i, d := range recent {
		if d.Mixed {
			return c, reasonPendingDetail
		}
		scale[i] = 1
		if likelySplit(d.PreClose, c.Price) {
			scale[i], split = c.Price/d.PreClose, true
		}
		cash += d.Cash * scale[i]
	}
	if cash <= 0 {
		if oneYear {
			return c, "近一年沒有已除息的現金股利"
		}
		return c, "最近一年多沒有配息"
	}
	c.CurYield = cash / c.Price * 100
	if split {
		c.Note = "近一年疑似股票分割，分割前的配息改用配息 ÷ 除息前股價計算"
	}

	// 多年模式的月配平均分到 12 個月；近一年模式即使有 12 筆也依各筆的月份和金額分配。
	even := !oneYear && c.Freq >= 12
	c.Mix = r.weightedMix(recent, scale)
	c.setPays(r, recent, scale, stockOnly, even)
	if c.Kind == "ETF" && c.Mix == nil && !c.Overseas { // setPays 已經把每一筆都當作全部要算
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

	c.setShare(cash, even)
	return c, ""
}

// weightedMix 是最近一年依金額（換算分割後）加權的配息來源組成；都沒有揭露時回傳 nil。
func (r *ViewRow) weightedMix(recent []Div, scale []float64) *DistMix {
	var avg DistMix
	withMix := 0.0
	for i, d := range recent {
		if m := r.mixOn(d.Date); m != nil {
			w := d.Cash * scale[i]
			avg.Dividend += m.Dividend * w
			avg.Interest += m.Interest * w
			avg.Equalization += m.Equalization * w
			avg.Capital += m.Capital * w
			avg.Other += m.Other * w
			withMix += w
		}
	}
	if withMix <= 0 {
		return nil
	}
	avg.Dividend /= withMix
	avg.Interest /= withMix
	avg.Equalization /= withMix
	avg.Capital /= withMix
	avg.Other /= withMix
	return &avg
}

// setPays 記下最近一年每一次配息（c.pays）和入帳月份（even 時平均分到 12 個月），
// 以及每配 1 元有多少要算二代健保補充保費（c.Taxable）。
// ETF 依每一次的配息來源組成計算，只配海外所得的不算；要先設好 c.Mix 和 c.Overseas。
func (c *Candidate) setPays(r *ViewRow, recent []Div, scale []float64, stockOnly []payment, even bool) {
	for i, d := range recent {
		k := scale[i]
		p := payment{cash: d.Cash * k, subj: (d.Cash + parValue*d.Stock) * k, month: -1}
		if !even {
			p.month = r.payMonth(d)
		}
		if c.Kind == "ETF" {
			m := r.mixOn(d.Date)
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
}

// payMonth 是一次配息的入帳月份（0–11）：ETF 用集保公布的發放日，其他（或查不到發放日）以除息的下個月估算。
func (r *ViewRow) payMonth(d Div) int {
	if dist := r.dist(d.Date); dist != nil {
		if t := mustDay(dist.Pay); !t.IsZero() {
			return int(t.Month()) - 1
		}
	}
	return int(d.date.Month()) % 12
}

// setShare 依 c.pays 的入帳月份算出一年的配息在各月份的比例（c.Share、c.Months；even 時平均分到 12 個月），
// 以及要算補充保費的部分在各月份的比例（c.subjShare）。cash 是一年的現金合計。
func (c *Candidate) setShare(cash float64, even bool) {
	subj, spread := 0.0, 0.0 // spread：平均分到 12 個月的部分
	for _, p := range c.pays {
		subj += p.subj
		if p.month < 0 {
			spread += p.subj
		}
	}
	for m := range c.Share {
		if even {
			c.Share[m] = 1.0 / 12
		}
		if subj > 0 {
			c.subjShare[m] = spread / subj / 12
		}
	}
	for _, p := range c.pays {
		if p.month < 0 {
			continue
		}
		c.Share[p.month] += p.cash / cash // 平均分配時這裡只剩只配股的，現金是 0
		if subj > 0 {
			c.subjShare[p.month] += p.subj / subj
		}
	}
	for m, s := range c.Share {
		if s > 0 {
			c.Months = append(c.Months, m+1)
		}
	}
}

// totalReturn 算從 firstY 年第一次除息前買進、一路抱到現在的含息報酬（%）。
// 領到的現金不再投入；配股（包括只有除權的）會讓股數變多。前後兩次除息前股價差 2.2 倍以上（多半是股票分割）時算不出來，回傳 nil。
// 門檻刻意比試算換算配息用的 likelySplit（兩倍）寬：腰斬的股票（跌一半多一點）仍算得出負的含息報酬，
// 會被「賺股息、賠價差」擋下；真實資料裡這種比剛好一比二分割的多（後者會被誤擋）。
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

// usesOutside：配置 y（對應 used）有沒有投入 pool 以外的標的。
func usesOutside(used []Candidate, y []float64, pool []Candidate) bool {
	in := make(map[string]bool, len(pool))
	for _, c := range pool {
		in[c.Code] = true
	}
	for j, v := range y {
		if v > 1e-9 && !in[used[j].Code] {
			return true
		}
	}
	return false
}

// holdings 是配置裡金額不是零的檔數。
func holdings(y []float64) int {
	n := 0
	for _, v := range y {
		if v > 1e-9 {
			n++
		}
	}
	return n
}

func sum(xs []float64) float64 {
	t := 0.0
	for _, x := range xs {
		t += x
	}
	return t
}

// payFreq 從最近五次配息日期之間的間隔（取中位數，不受某次提早或延後影響）估計一年配幾次。
// 只看最近幾次，改變配息頻率（例如季配改月配）時才不會落後一兩年；
// 四個間隔的中位數取中間兩個的平均，7 月、11 月這種間隔一長一短的半年配才不會被當成一年三次。
func payFreq(dates []time.Time) int {
	if len(dates) < 2 {
		return 1
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i].Before(dates[j]) })
	dates = dates[max(0, len(dates)-5):]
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

// pruneTolerance：拿掉零頭後的本金最多只能比最佳解多這個比例，否則保留零頭。
const pruneTolerance = 0.001

// solve 先解出本金最少的配法，再把占比不到 1% 的非必選零頭一次拿掉重算；本金多不到 0.1% 才採用，
// 買起來比較單純又幾乎不多花錢（線性規劃的頂點解本來就只有少數幾檔）。
// 回傳實際用到的標的清單和各檔金額；湊不到時金額是 nil。
func solve(pool []Candidate, o PlanOpts, spread int) ([]Candidate, []float64) {
	y := allocatePlan(pool, o, spread)
	if y == nil {
		return pool, nil
	}
	total := sum(y)
	cutoff := total * 0.01
	var keep, unused []int // 先記索引：多半沒有零頭，不必複製候選
	for j, v := range y {
		switch {
		case v <= 1e-9:
			unused = append(unused, j) // 沒被選到的也留著，拿掉零頭之後可能要改用它們
		case v >= cutoff || o.Required[pool[j].Code] > 0:
			keep = append(keep, j)
		}
	}
	if len(keep)+len(unused) == len(pool) {
		return pool, y // 沒有零頭
	}
	pruned := make([]Candidate, 0, len(keep)+len(unused))
	for _, j := range append(keep, unused...) {
		pruned = append(pruned, pool[j])
	}
	if y2 := allocatePlan(pruned, o, spread); y2 != nil && sum(y2) <= total*(1+pruneTolerance) {
		return pruned, y2
	}
	return pool, y
}

type holdingFloor struct {
	index  int
	amount float64 // 每元月領目標所需的最低投入金額
}

func allocatePlan(pool []Candidate, o PlanOpts, spread int) []float64 {
	if o.Monthly <= 0 {
		return nil
	}
	caps := capsFor(pool, o)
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
	return allocate(pool, o.EveryMonth, spread, caps, floors...)
}

// allocate 找出本金最少的配法：每個月（everyMonth 時是 12 個月的每一個月，否則是全年平均每月）至少領到 1 元，
// 每一檔最多占投入總額的 1/spread；caps 不是 nil 時，第 j 檔最多投入 caps[j]（無限大表示不限）；floors 是必選股的最低投入。
// 回傳各檔要投入多少（以「每月目標 1 元」為單位，乘上每月目標就是元）；湊不到時回傳 nil。
func allocate(cands []Candidate, everyMonth bool, spread int, caps []float64, floors ...holdingFloor) []float64 {
	if spread < 1 || spread > len(cands) {
		return nil
	}
	if !everyMonth && len(floors) == 0 {
		return allocateAverage(cands, spread, caps)
	}
	return allocateLP(cands, everyMonth, spread, caps, floors...)
}

// monthRate 是每投入 1 元在第 m 個月預估領到多少（全年平均時只有 m = 0，是平均每月）。
// 線性規劃的限制、欄生成的定價、候選池的排序和整數股的收入都用它，四者才會一致。
func (c *Candidate) monthRate(m int, everyMonth bool) float64 {
	if everyMonth {
		return c.lp/100*c.Share[m] + c.premShift[m]
	}
	return c.lp / 100 / 12
}

// periods 是收入要達標的期數（monthRate 的 m 從 0 到 periods−1）：每個月都要入帳時 12 期，全年平均只有 1 期。
func periods(everyMonth bool) int {
	if everyMonth {
		return 12
	}
	return 1
}

// 「本金最少、收入至少多少」直接用單形法解要兩階段；它的對偶問題原點就可行，
// 解完後對偶問題每一條限制的影子價格，剛好就是原問題各檔要投入的金額。
// 湊不到時金額是 nil，另外兩個回傳值改成對偶問題的無界方向；單形法沒有收斂時三個都是零值。
func solveDual(cands []Candidate, everyMonth bool, spread int, caps []float64, floors ...holdingFloor) ([]float64, []float64, float64) {
	n, months := len(cands), periods(everyMonth)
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
			row[m] = c.monthRate(m, everyMonth)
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
	if z == nil {
		return nil, nil, 0 // 沒有收斂
	}
	// y 是 nil 時對偶無界：原問題湊不到，z 是無界方向（每月收入、分散限制的部分），allocateLP 用來找能補上的標的。
	for j := range y {
		y[j] = max(y[j], 0) // 去掉浮點誤差造成的 -0.0000000001
	}
	return y, z[:months], sum(z[spreadStart:]) / float64(spread)
}

// simplex 解「最大化 c·z，限制 A z ≤ b、z ≥ 0」，b 都要 ≥ 0（原點可行）。
// 直接更新傳入的 A、b、c，欄位只存非基底變數。用 Bland 規則選進出變數，避免退化時繞圈。
// 回傳最佳解 z 和每一條限制的影子價格（對偶解）；無界時回傳無界方向和 nil；轉太多次沒有收斂時都回傳 nil。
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
	// eps 判斷還能不能改進，要跟目標係數的大小成比例：必選股很大、目標很小時係數可以差到百萬倍，
	// 固定的門檻會把捨入誤差當成還能改進，選進一欄卻找不到主元而誤判成無界。
	// 主元要大於 pivotEps，太小的主元只是捨入誤差，拿來除會讓整張表失真。
	const eps, pivotEps = 1e-11, 1e-9
	gainEps := eps
	for _, x := range c {
		gainEps = max(gainEps, eps*math.Abs(x))
	}
	for iter := 0; ; iter++ {
		if iter == 20000 { // 轉了 2 萬次還沒收斂：不要把半途的結果當成答案
			return nil, nil
		}
		col := -1
		for j, gain := range c {
			if gain > gainEps && (col < 0 || columns[j] < columns[col]) {
				col = j
			}
		}
		if col < 0 {
			break
		}
		row, best := -1, 0.0
		for i := 0; i < m; i++ {
			if A[i][col] <= pivotEps {
				continue
			}
			r := b[i] / A[i][col]
			if row < 0 || r < best-eps || (r <= best+eps && basis[i] < basis[row]) {
				row, best = i, r
			}
		}
		if row < 0 { // 無界：沿著這一欄可以一直增加
			ray := make([]float64, n)
			if columns[col] < n {
				ray[columns[col]] = 1
			}
			for i, bv := range basis {
				if bv < n {
					ray[bv] = -A[i][col]
				}
			}
			return ray, nil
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
			// 退化的主元會讓右手邊變成 -1e-16 之類的負數，當成 0：負的比值會破壞可行性，Bland 規則也就不保證不循環
			b[i] = max(b[i]-f*b[row], 0)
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
