//go:build !js

package main

// fetch.go — 向證交所與櫃買中心抓資料、解析成程式內的結構。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	twseOpenAPI = "https://openapi.twse.com.tw"
	twseHost    = "www.twse.com.tw" // 防爬蟲很敏感：請求間隔拉長、有請求數上限、回 HTML 就當作被封鎖
	twseBase    = "https://" + twseHost
	tpexBase    = "https://www.tpex.org.tw"
	fundclear   = "https://www.fundclear.com.tw"
	client      = &http.Client{Timeout: 90 * time.Second}

	// 每個主機兩次請求之間至少間隔多久。www.twse.com.tw 的防爬蟲很敏感，間隔拉長。
	gaps = map[string]time.Duration{
		twseHost:               20 * time.Second,
		"openapi.twse.com.tw":  2 * time.Second,
		"www.tpex.org.tw":      2 * time.Second,
		"www.fundclear.com.tw": 3 * time.Second,
	}
	hitMu        sync.Mutex
	lastHit      = map[string]time.Time{}
	blockedUntil = map[string]time.Time{} // 被防爬蟲封鎖的主機，這段時間內所有請求直接放棄，不再去敲門

	blockCooldown = 30 * time.Minute

	errBlocked = errors.New("證交所的防爬蟲機制暫時封鎖了這台電腦的 IP，稍後會自動再試")
	// errNotSent：還在封鎖冷卻中，請求根本沒有送出。訊息和 errBlocked 相同，errors.Is(err, errBlocked) 也成立。
	errNotSent = fmt.Errorf("%w", errBlocked)
)

// Table 是證交所／櫃買中心網站 JSON 回應裡常見的表格格式。
type Table struct {
	Fields []string `json:"fields"`
	Data   [][]any  `json:"data"`
}

// TwseResp 是證交所 rwd 介面的回應：有時資料在最上層，有時在 tables 裡。
type TwseResp struct {
	Stat string `json:"stat"`
	Table
	Tables []Table `json:"tables"`
}

// Event 是除權除息計算結果表的一筆：已除息的現金配息，或只有除權的（Cash 是 0，Stock 記配幾股）。
type Event struct {
	Code     string
	Market   string
	Date     time.Time
	Cash     float64 // 每股現金股利（元）；只有除權時是 0
	PreClose float64 // 除息前收盤價，0 表示不知道
	Mixed    bool    // 上市「權息」：證交所只公布「權值+息值」，Cash 含股票股利的價值
	Stock    float64 // 每股配幾股；現金增資等沒有無償配股的除權，換算成價值相同的股數
}

// Announce 是除權除息預告表的一筆：除息前就公布，現金股利與配股分開列。
type Announce struct {
	Code, Market, Name, Kind string
	Date                     time.Time
	Cash, StockRatio         float64
}

// stock 是每股配幾股；有些來源寫的是每千股配幾股。
func (a Announce) stock() float64 {
	if a.StockRatio >= 1 {
		return a.StockRatio / 1000
	}
	return a.StockRatio
}

// Row 是某一天某一檔證券的資料，也是網頁與 CSV 的一列。
type Row struct {
	Market, Kind, Code, Name string
	Close                    float64
	HasClose                 bool
	Yield                    float64
	HasYield                 bool
	Div                      string // 每股股利，或 ETF 近 12 個月配息合計
	Basis                    string // 股利依據
	Times                    string // ETF 配息次數
	PE, PB                   string
}

// market 描述一個市場：OpenAPI 的網址與欄位名稱，以及歷年除權息紀錄怎麼抓、怎麼解析。
type market struct {
	label, prefix                         string // 顯示名稱、快取檔名前綴
	ratioURL, quoteURL, announceURL       string
	code, name, close, pe, pb, yield, div string // OpenAPI 欄位名稱；div 空白表示沒有這個欄位
	aDate, aCode, aName, aKind, aCash     string // 預告表欄位名稱
	aStock                                string
	budgeted                              bool // 歷年除權息紀錄在 www.twse.com.tw：每次更新受 -twse 請求數上限限制
	get                                   func(from, to time.Time) ([]byte, error)
	parse                                 func(b []byte, market string) ([]Event, error)
}

var (
	twse = market{label: "上市", prefix: "twse",
		ratioURL:    twseOpenAPI + "/v1/exchangeReport/BWIBBU_ALL",
		quoteURL:    twseOpenAPI + "/v1/exchangeReport/STOCK_DAY_ALL",
		announceURL: twseOpenAPI + "/v1/exchangeReport/TWT48U_ALL",
		code:        "Code", name: "Name", close: "ClosingPrice", pe: "PEratio", pb: "PBratio", yield: "DividendYield",
		aDate: "Date", aCode: "Code", aName: "Name", aKind: "Exdividend", aCash: "CashDividend", aStock: "StockDividendRatio",
		budgeted: true, get: twseGet, parse: parseTWSE}
	tpex = market{label: "上櫃", prefix: "tpex",
		ratioURL:    tpexBase + "/openapi/v1/tpex_mainboard_peratio_analysis",
		quoteURL:    tpexBase + "/openapi/v1/tpex_mainboard_quotes",
		announceURL: tpexBase + "/openapi/v1/tpex_exright_prepost",
		code:        "SecuritiesCompanyCode", name: "CompanyName", close: "Close", pe: "PriceEarningRatio",
		pb: "PriceBookRatio", yield: "YieldRatio", div: "DividendPerShare",
		aDate: "ExRrightsExDividendDate", aCode: "SecuritiesCompanyCode", aName: "CompanyName",
		aKind: "ExRrightsExDividend", aCash: "CashDividend", aStock: "StockDividendRatio",
		get: tpexGet, parse: parseTPEx}
	markets = []market{twse, tpex}
)

// fetchSnapshot 抓一個市場當天的本益比／殖利率與收盤價，組成股票列與 ETF 列，並回傳資料日期。
func fetchSnapshot(m market) ([]Row, time.Time, error) {
	var ratios, quotes []map[string]any
	if err := fetchJSON(m.ratioURL, &ratios); err != nil {
		return nil, time.Time{}, fmt.Errorf("%s本益比／殖利率：%w", m.label, err)
	}
	if err := fetchJSON(m.quoteURL, &quotes); err != nil {
		return nil, time.Time{}, fmt.Errorf("%s收盤價：%w", m.label, err)
	}
	if len(ratios) == 0 || len(quotes) == 0 {
		return nil, time.Time{}, fmt.Errorf("%s資料是空的", m.label)
	}
	date, err := parseDate(str(ratios[0]["Date"]))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("%s資料日期看不懂：%w", m.label, err)
	}
	// 兩個端點更新的時間不一樣：日期對不上時收盤價會存到別天，寧可這次先不存，稍後再抓。
	if qd, err := parseDate(str(quotes[0]["Date"])); err == nil && !qd.Equal(date) {
		return nil, time.Time{}, fmt.Errorf("%s本益比是 %s、收盤價是 %s 的資料，還沒同步", m.label, day(date), day(qd))
	}
	return marketRows(m, ratios, quotes), date, nil
}

// marketRows 把一個市場的本益比／殖利率資料配上收盤價組成股票列，再把 00 開頭的證券列為 ETF。
func marketRows(m market, ratios, quotes []map[string]any) []Row {
	closeOf := map[string]any{}
	for _, x := range quotes {
		closeOf[str(x[m.code])] = x[m.close]
	}
	var rows []Row
	for _, p := range ratios {
		code := str(p[m.code])
		row := Row{Market: m.label, Kind: "股票", Code: code, Name: str(p[m.name]),
			PE: str(p[m.pe]), PB: str(p[m.pb]), Basis: "最近年度股利"}
		if d, ok := num(p[m.div]); ok {
			row.Div = fmtNum(d)
		}
		row.Close, row.HasClose = num(closeOf[code])
		row.Yield, row.HasYield = num(p[m.yield])
		rows = append(rows, row)
	}
	for _, x := range quotes {
		if code := str(x[m.code]); strings.HasPrefix(code, "00") { // 00 開頭是 ETF
			row := Row{Market: m.label, Kind: "ETF", Code: code, Name: str(x[m.name]), Basis: "近 12 個月配息"}
			row.Close, row.HasClose = num(x[m.close])
			rows = append(rows, row)
		}
	}
	return rows
}

// fetchAnnounces 抓除權除息預告表，只留有現金股利的。
func fetchAnnounces(m market) ([]Announce, error) {
	var list []map[string]any
	if err := fetchJSON(m.announceURL, &list); err != nil {
		return nil, fmt.Errorf("%s除權除息預告表：%w", m.label, err)
	}
	var out []Announce
	for _, x := range list {
		cash, ok := num(x[m.aCash])
		d, err := parseDate(str(x[m.aDate]))
		if !ok || cash <= 0 || err != nil {
			continue
		}
		ratio, _ := num(x[m.aStock])
		out = append(out, Announce{Code: str(x[m.aCode]), Market: m.label, Name: str(x[m.aName]),
			Kind: str(x[m.aKind]), Date: d, Cash: cash, StockRatio: ratio})
	}
	return out, nil
}

// ---------- 除權除息計算結果表（歷年配息） ----------

func twseGet(from, to time.Time) ([]byte, error) {
	u := fmt.Sprintf("%s/rwd/zh/exRight/TWT49U?startDate=%s&endDate=%s&response=json",
		twseBase, from.Format("20060102"), to.Format("20060102"))
	return fetchRaw("GET", u, nil)
}

func tpexGet(from, to time.Time) ([]byte, error) {
	form := url.Values{
		"startDate": {from.Format("2006/01/02")},
		"endDate":   {to.Format("2006/01/02")},
		"response":  {"json"},
	}
	return fetchRaw("POST", tpexBase+"/www/zh-tw/bulletin/exDailyQ", form)
}

// parseTWSE 解析證交所 TWT49U。查詢期間沒有任何除權息時，證交所回的 stat 不是 OK，那是合法的空結果。
func parseTWSE(b []byte, mk string) ([]Event, error) {
	var r TwseResp
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if r.Stat != "OK" {
		if strings.Contains(r.Stat, "沒有符合") {
			return nil, nil
		}
		return nil, fmt.Errorf("證交所回應 stat=%q", r.Stat)
	}
	return tableEvents(r.Table, mk, twseCols)
}

// parseTPEx 解析櫃買中心 exDailyQ。
func parseTPEx(b []byte, mk string) ([]Event, error) {
	var r TwseResp
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if !strings.EqualFold(r.Stat, "ok") {
		return nil, fmt.Errorf("櫃買中心回應 stat=%q", r.Stat)
	}
	if len(r.Tables) == 0 {
		return nil, errors.New("回應裡沒有資料表")
	}
	return tableEvents(r.Tables[0], mk, tpexCols)
}

// evCols 是計算結果表要用到的欄位名稱；空字串表示這個市場沒有這一欄。
type evCols struct {
	date, code, pre, ref, cash string
	kind                       string // 證交所「權/息」：權、息、權息
	rights                     string // 櫃買「權值」
	stock                      string // 櫃買「每仟股無償配股」
}

var (
	twseCols = evCols{date: "資料日期", code: "股票代號", pre: "除權息前收盤價", ref: "除權息參考價", cash: "權值+息值", kind: "權/息"}
	tpexCols = evCols{date: "除權息日期", code: "代號", pre: "除權息前收盤價", ref: "除權息參考價", cash: "息值",
		rights: "權值", stock: "每仟股無償配股"}
)

// tableEvents 把除權除息計算結果表轉成事件：配現金的，和只有除權的（配股或現金增資，現金是 0）。
// 除權要記下來，算含息報酬時股數才會變多，不然除權後股價變低會被當成虧損。
// 不知道配幾股時，用「除權前股價 − 現金」÷ 參考價 換算成價值相同的股數。
func tableEvents(t Table, mk string, c evCols) ([]Event, error) {
	idx := func(name string) int {
		if name == "" {
			return -2 // 這個市場沒有這一欄
		}
		return col(t.Fields, name)
	}
	id, ic, ip, ir, iv, ik, irt, is := idx(c.date), idx(c.code), idx(c.pre), idx(c.ref), idx(c.cash), idx(c.kind), idx(c.rights), idx(c.stock)
	for _, i := range []int{id, ic, ip, ir, iv, ik, irt, is} {
		if i == -1 {
			return nil, fmt.Errorf("欄位格式改變了：%v", t.Fields)
		}
	}
	var out []Event
	for _, row := range t.Data {
		d, err := parseDate(str(cell(row, id)))
		if err != nil {
			continue
		}
		v, _ := num(cell(row, iv))
		pre, _ := num(cell(row, ip))
		ref, _ := num(cell(row, ir))
		e := Event{Code: str(cell(row, ic)), Market: mk, Date: d, PreClose: pre}
		equiv := func(cash float64) float64 { // 價值相同的股數
			if pre > 0 && ref > 0 && pre-cash > ref {
				return (pre-cash)/ref - 1
			}
			return 0
		}
		if c.kind != "" { // 證交所
			switch str(cell(row, ik)) {
			case "息":
				e.Cash = v
			case "權息":
				e.Cash, e.Mixed = v, true // 現金和配股要等明細才拆得開
			case "權":
				e.Stock = equiv(0)
			default:
				continue
			}
		} else { // 櫃買：現金和配股分開列
			e.Cash = v
			if s, ok := num(cell(row, is)); ok && s > 0 {
				e.Stock = s / 1000
			} else if r, ok := num(cell(row, irt)); ok && r > 0 {
				e.Stock = equiv(v)
			}
		}
		if e.Cash > 0 || e.Stock > 0 {
			out = append(out, e)
		}
	}
	return out, nil
}

// ---------- 上市「權息」明細 ----------

// fetchDetail 抓證交所某一次「權息」的明細（TWT49UDetail），回傳每股現金股利（元）與每千股無償配股（股）。
// 計算結果表只給「權值+息值」合計，要靠這裡才能把現金拆出來。
func fetchDetail(code string, date time.Time) (cash, stock float64, err error) {
	u := fmt.Sprintf("%s/rwd/zh/exRight/TWT49UDetail?STK_NO=%s&T1=%s&response=json",
		twseBase, url.QueryEscape(code), date.Format("20060102"))
	var r TwseResp
	if err := fetchJSON(u, &r); err != nil {
		return 0, 0, err
	}
	if !strings.EqualFold(r.Stat, "ok") || len(r.Data) == 0 {
		return 0, 0, fmt.Errorf("證交所回應 stat=%q", r.Stat)
	}
	ic, is := -1, -1
	for i, f := range r.Fields {
		switch {
		case strings.Contains(f, "現金股利"):
			ic = i
		case strings.Contains(f, "無償配股"):
			is = i
		}
	}
	if ic < 0 || is < 0 {
		return 0, 0, fmt.Errorf("欄位格式改變了：%v", r.Fields)
	}
	// 格式像 "1.2 元／股"、"10 股"、""（沒有）。看不懂的不能當 0 存起來，要回錯誤讓它之後再抓。
	lead := func(v any) (float64, error) {
		f := strings.Fields(str(v))
		if len(f) == 0 {
			return 0, nil
		}
		n, ok := num(f[0])
		if !ok {
			return 0, fmt.Errorf("明細格式改變了：%q", str(v))
		}
		return n, nil
	}
	cash, err = lead(cell(r.Data[0], ic))
	if err != nil {
		return 0, 0, err
	}
	stock, err = lead(cell(r.Data[0], is))
	if err != nil {
		return 0, 0, err
	}
	if cash <= 0 && stock <= 0 {
		return 0, 0, errors.New("明細裡沒有現金也沒有配股")
	}
	return cash, stock, nil
}

// ---------- ETF 配息組成（集保基金資訊觀測站） ----------

// overseasRule 判斷收益分配規則是不是只分配投資中華民國境外的所得：這種配息是海外所得，不扣二代健保補充保費。
// 規則裡同時提到境內（包括「境內外」）就當作有國內所得。
var (
	overseasRule = regexp.MustCompile(`中華民國境外|非投資(於)?中華民國|中華民國及(中國)?大陸地區\S{0,12}以外`)
	domesticRule = regexp.MustCompile(`中華民國境內`)
)

// isOverseas 判斷收益分配規則是不是只分配境外所得（不用扣二代健保補充保費）。
func isOverseas(rule string) bool {
	return overseasRule.MatchString(rule) && !domesticRule.MatchString(rule)
}

// fetchETFDists 抓集保「ETF 觀測站」的配息資訊：上市、上櫃 ETF 每次收益分配的金額、發放日與預估組成占比。
// from、to 是除息日的範圍。一頁最多 999 筆，抓到最後一頁為止。
func fetchETFDists(from, to time.Time) ([]ETFDist, error) {
	type item struct {
		StockNo, ExDivDate, PayDate, DisAmount, DisRule string
		DivDet1, DivDet2, DivDet3, DivDet4, DivDet5     string
	}
	var out []ETFDist
	for page := 1; page <= 30; page++ {
		req := map[string]any{"_pageNum": page, "_pageSize": 999, "etfType": "", "searchName": "",
			"exDividendDateStart": from.Format("2006/01/02"), "exDividendDateEnd": to.Format("2006/01/02"),
			"payDateStart": "", "payDateEnd": ""}
		var resp struct {
			List       []item `json:"list"`
			IsLastPage bool   `json:"isLastPage"`
			Message    string `json:"message"`
		}
		body, _ := json.Marshal(req)
		b, err := fetchBody("POST", fundclear+"/api/etf/dividend/query-dividend", bytes.NewReader(body), "application/json")
		if err == nil {
			err = json.Unmarshal(b, &resp)
		}
		if err != nil {
			return nil, fmt.Errorf("ETF 配息組成：%w", err)
		}
		if resp.Message != "" && resp.List == nil {
			return nil, fmt.Errorf("ETF 配息組成：%s", resp.Message)
		}
		for _, x := range resp.List {
			amt, ok := num(x.DisAmount)
			d, err := parseDate(x.ExDivDate)
			if !ok || amt <= 0 || err != nil { // 還沒決定金額的寫 -9999
				continue
			}
			e := ETFDist{Code: strings.TrimSpace(x.StockNo), Date: day(d), Amount: amt,
				Overseas: isOverseas(x.DisRule)}
			if pd, err := parseDate(x.PayDate); err == nil {
				e.Pay = day(pd)
			}
			var v [5]float64
			for i, f := range []string{x.DivDet1, x.DivDet2, x.DivDet3, x.DivDet4, x.DivDet5} {
				v[i], _ = num(f)
			}
			if sum(v[:]) > 1 { // 全部是 0 表示沒有揭露
				e.Mix = &DistMix{v[0], v[1], v[2], v[3], v[4]}
			}
			out = append(out, e)
		}
		if resp.IsLastPage || len(resp.List) == 0 {
			break
		}
	}
	return out, nil
}

// ---------- 網路 ----------

func fetchJSON(u string, v any) error {
	b, err := fetchRaw("GET", u, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		snippet := []rune(string(b))
		if len(snippet) > 80 {
			snippet = snippet[:80]
		}
		return fmt.Errorf("回應不是預期的 JSON（%v）：%s", err, string(snippet))
	}
	return nil
}

func fetchRaw(method, u string, form url.Values) ([]byte, error) {
	if form == nil {
		return fetchBody(method, u, nil, "")
	}
	return fetchBody(method, u, strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
}

// blocked 說明這個主機是不是還在被封鎖的冷卻期。
func blocked(host string) bool {
	hitMu.Lock()
	defer hitMu.Unlock()
	return time.Now().Before(blockedUntil[host])
}

func fetchBody(method, u string, body io.Reader, contentType string) ([]byte, error) {
	pu, err := url.Parse(u)
	if err != nil {
		return nil, err
	}
	if blocked(pu.Host) {
		return nil, errNotSent
	}
	// 同一個主機的請求之間保持間隔：先預約時段再睡，等待時不佔住鎖，其他主機的請求不必跟著排隊。
	hitMu.Lock()
	at := time.Now()
	if t, ok := lastHit[pu.Host]; ok && t.Add(gaps[pu.Host]).After(at) {
		at = t.Add(gaps[pu.Host])
	}
	lastHit[pu.Host] = at
	hitMu.Unlock()
	time.Sleep(time.Until(at))
	if blocked(pu.Host) { // 排隊等待的時候，別的請求可能已經發現被封鎖了
		return nil, errNotSent
	}

	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; twyield/2.0)")
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	// 封鎖頁不一定回非 200；JSON 端點回了 HTML 也一律當成被封鎖。被封鎖後這個主機冷卻一段時間，所有請求都先不送。
	if bytes.Contains(b, []byte("SECURITY REASONS")) ||
		(pu.Host == twseHost && bytes.HasPrefix(bytes.TrimSpace(b), []byte("<"))) {
		hitMu.Lock()
		blockedUntil[pu.Host] = time.Now().Add(blockCooldown)
		hitMu.Unlock()
		return nil, errBlocked
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return b, nil
}
