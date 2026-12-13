package main

// view.go — 桌面版與瀏覽器版存股規劃共用的市場資料與年度統計。

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// Div 是合併後的一次配息（或只有除權）。
type Div struct {
	Date     string  `json:"date"`
	Cash     float64 `json:"cash"`     // 0 表示只有除權
	PreClose float64 `json:"preClose"` // 0 表示不知道
	Market   string  `json:"market"`
	Mixed    bool    `json:"mixed"`  // 金額含股票股利價值（上市權息、沒有預告表可以拆）
	Stock    float64 `json:"stock"`  // 每股配幾股（知道時才有，算含息報酬用）
	Source   string  `json:"source"` // 結果表 / 預告表 / 兩者 / 結果表＋明細
	date     time.Time
}

// Yield 是這次配息占除息前股價的比例，不知道股價時回傳 false。
func (d Div) Yield() (float64, bool) {
	if d.PreClose <= 0 {
		return 0, false
	}
	return d.Cash / d.PreClose, true
}

// likelySplit 說明除息前股價 pre 跟現在股價 price 差到兩倍以上：幾乎只可能是股票分割，
// 這時每股配息跟現在的股價不能直接相除。
func likelySplit(pre, price float64) bool { return pre > 2*price }

// YearStat 是一檔證券某一年（依除息日）的配息合計。
type YearStat struct {
	Year    int      `json:"year"`
	Cash    float64  `json:"cash"`
	Yield   *float64 `json:"yield"` // 百分比；有配息查不到除息前股價時是 nil
	N       int      `json:"n"`
	Mixed   bool     `json:"mixed"`
	Covered bool     `json:"covered"` // 這一年的資料完整
	noPrice bool
	yield   float64
}

// Next 是預告表上還沒除息的下一次配息。
type Next struct {
	Date     string   `json:"date"`
	Cash     float64  `json:"cash"`
	Stock    float64  `json:"stock,omitempty"` // 每股配幾股（例如 0.05 是每千股配 50 股）
	EstYield *float64 `json:"estYield"`        // 這次配息 ÷ 最新收盤價（%）
}

// ViewRow 是總表的一列。
type ViewRow struct {
	Market   string     `json:"market"`
	Kind     string     `json:"kind"`
	Code     string     `json:"code"`
	Name     string     `json:"name"`
	Date     string     `json:"date"` // 這一列的資料日期
	Close    *float64   `json:"close"`
	Yield    *float64   `json:"yield"`
	Div      string     `json:"div"`
	Basis    string     `json:"basis"`
	Times    string     `json:"times"`
	PE       string     `json:"pe"`
	PB       string     `json:"pb"`
	AvgCash  []*float64 `json:"avgCash"`  // 依 View.Wins 的順序
	AvgYield []*float64 `json:"avgYield"` // 百分比
	Paid     *int       `json:"paid"`     // 近 View.PaidYears 年有配息的年數
	Next     *Next      `json:"next,omitempty"`
	Note     string     `json:"note,omitempty"`

	years  []YearStat        // 新到舊
	divs   []Div             // 舊到新
	byYear map[int]*YearStat // 每一年（依除息日）的現金配息合計，存規劃用
	dists  []ETFDist         // ETF 每次配息的來源組成，依除息日由舊到新、不重複（dist 用二分搜尋）
	mkts   []string          // 這一列有資料的市場（上櫃轉上市的會有兩個），算涵蓋年度用
}

// View 是計算好的一整份資料，網頁和 CSV 都從這裡拿。
type View struct {
	DataDate  string            `json:"dataDate"`
	Built     int64             `json:"built"` // 算好的時間（UnixNano）：網頁用它判斷資料有沒有換新
	Dates     map[string]string `json:"dates"` // 各市場的資料日期
	Wins      []int             `json:"wins"`
	PaidYears int               `json:"paidYears"`
	Years     []int             `json:"years"` // 歷年欄位，新到舊
	Coverage  []CoverageInfo    `json:"coverage"`
	Rows      []ViewRow         `json:"rows"`

	byCode    map[string]int
	cov       map[string]map[int]time.Time
	end       time.Time
	dataYear  map[string]int // 各市場資料日期的年份（Dates 解析一次存起來，covered 很常用）
	planMu    sync.Mutex
	planning  map[string]*planCache // 依 planKey 存篩選與配置結果，最多 planSlots 份
	planOrder []string              // planning 的鍵，依最後用到的先後（滿了先拿掉最久沒用到的）
	evals     struct {              // 每一列的試算結果，見 evaluated
		key  evalOpts
		rows []evaluation
	}
	encoded struct { // /api/view 的 JSON：View 建好後不會變，第一次請求時編碼一次
		once sync.Once
		json []byte
	}
}

type evaluation struct {
	done bool
	c    Candidate
	why  string
}

// covered 說明某市場某一年的資料是否完整：過去的年份要抓到 12/31；今年只要有抓過，之後的配息由預告表補上。
func (v *View) covered(market string, y int) bool {
	if dy, ok := v.dataYear[market]; ok && y > dy {
		return true // 年初這個市場的資料還停在去年：今年還不可能有配息
	}
	t, ok := v.cov[market][y]
	return ok && (t.Month() == 12 && t.Day() == 31 || y == v.end.Year())
}

// coversYears 說明這一列 from～to 年的配息資料是否完整。
// 一檔證券的配息可能分散在兩個市場（上櫃轉上市），每個有配息的市場都要涵蓋才算。
func (v *View) coversYears(r *ViewRow, from, to int) bool {
	for _, m := range r.mkts {
		for y := from; y <= to; y++ {
			if !v.covered(m, y) {
				return false
			}
		}
	}
	return true
}

// 兩個市場跨年不同步時，滾動視窗只需要抓到該列的收盤日，完整年度仍須抓到年底。
func (v *View) coversWindow(r *ViewRow, from, to time.Time) bool {
	y := to.Year()
	for _, m := range r.mkts {
		if !v.covered(m, y) && v.cov[m][y].Before(to) {
			return false
		}
	}
	return v.coversYears(r, from.Year(), y-1)
}

// dist 回傳除息日是 date 的那一次 ETF 收益分配，沒有時回傳 nil。
func (r *ViewRow) dist(date string) *ETFDist {
	i, ok := slices.BinarySearchFunc(r.dists, date, func(d ETFDist, date string) int { return strings.Compare(d.Date, date) })
	if !ok {
		return nil
	}
	return &r.dists[i]
}

// mixOn 回傳除息日是 date 的那一次配息的來源組成；查不到或沒有揭露時回傳 nil。
func (r *ViewRow) mixOn(date string) *DistMix {
	if d := r.dist(date); d != nil {
		return d.Mix
	}
	return nil
}

// CoverageInfo 說明每個市場的歷年資料抓了哪些年。
type CoverageInfo struct {
	Market  string `json:"market"`
	Have    []int  `json:"have"`
	Missing []int  `json:"missing"`
}

// addYearDiv 累加一筆已除息的現金股利，回傳該筆殖利率供滾動視窗使用。
func addYearDiv(byYear map[int]*YearStat, d Div) (float64, bool) {
	y, hasY := d.Yield()
	ys := byYear[d.date.Year()]
	if ys == nil {
		ys = &YearStat{Year: d.date.Year()}
		byYear[d.date.Year()] = ys
	}
	ys.Cash += d.Cash
	ys.yield += y * 100
	ys.noPrice = ys.noPrice || !hasY
	ys.N++
	ys.Mixed = ys.Mixed || d.Mixed
	return y, hasY
}

// DistMix 是一次收益分配的來源組成（%）。
type DistMix struct {
	Dividend     float64 `json:"dividend"`     // 股利所得
	Interest     float64 `json:"interest"`     // 利息所得
	Equalization float64 `json:"equalization"` // 收益平準金：申購的錢裡預先留下來配息用的，配出來等於拿回本金
	Capital      float64 `json:"capital"`      // 已實現資本利得：賣股票、債券賺到的價差
	Other        float64 `json:"other"`        // 其他所得
}

// Subject 是要算二代健保補充保費的比例（%）：股利所得、利息所得，加上投信沒說明來源的部分（保守起見當作要算）。
func (m DistMix) Subject() float64 {
	unstated := 100 - (m.Dividend + m.Interest + m.Equalization + m.Capital + m.Other)
	return m.Dividend + m.Interest + max(unstated, 0)
}

// ETFDist 是一檔 ETF 一次收益分配：金額、發放日與來源組成。
type ETFDist struct {
	Code     string   `json:"-"`
	Date     string   `json:"date"`   // 除息交易日
	Pay      string   `json:"pay"`    // 發放日
	Amount   float64  `json:"amount"` // 每單位配多少（元）
	Mix      *DistMix `json:"mix"`    // 沒有揭露時是 nil
	Overseas bool     `json:"overseas"`
}
