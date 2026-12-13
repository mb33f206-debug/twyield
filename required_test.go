package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRequiredParams(t *testing.T) {
	q := url.Values{"monthly": {"30000"}, "required": {"0056, 00679b:100", "2330:1000"}}
	o, err := planOpts(q, 10)
	if err != nil || !maps.Equal(o.Required, map[string]int{"0056": 1, "00679B": 100, "2330": 1000}) {
		t.Fatalf("必選股解析錯誤：%v，%v", o.Required, err)
	}
	q.Set("exclude", "00679b")
	for _, bad := range []string{"00679B", ":1", "2330:0", "2330:1.5", "2330:", "2330:-5", "2330,2330:10", "2330:3:1", "23 30"} {
		q.Set("required", bad)
		if _, err := planOpts(q, 10); err == nil {
			t.Errorf("未拒絕無效必選股 %q", bad)
		}
	}
}

// 低殖利率的必選股排在一般候選池以外，而且只有六月除息。
func requiredView() *View {
	v := &View{end: mustDay("2026-01-01"), PaidYears: 3}
	for i := range planPool + 1 {
		r := ViewRow{Code: fmt.Sprint(1000 + i), Kind: "股票", Close: ptr(10.0), byYear: map[int]*YearStat{}}
		cash := 1.0
		if i == planPool {
			r.Code, r.Kind, cash = "0056", "ETF", 0.1
		}
		for year := 2023; year <= 2025; year++ {
			date := time.Date(year, 6, 1, 0, 0, 0, 0, time.UTC)
			r.byYear[year] = &YearStat{Cash: cash, yield: cash * 10}
			r.divs = append(r.divs, Div{Date: day(date), date: date, Cash: cash, PreClose: 10})
		}
		v.Rows = append(v.Rows, r)
	}
	return v
}

func TestRequiredPortfolioAndCache(t *testing.T) {
	v := requiredView()
	o := PlanOpts{Monthly: 100, Years: 3, Spread: 3, NHI: nhiDeduct}
	auto := buildPlan(v, o)
	if auto.Pool != planPool || auto.Capital <= 0 {
		t.Fatalf("自動配置失敗：%s", auto.Warn)
	}
	o.Required = map[string]int{"0056": 1}
	check := func() *Plan {
		t.Helper()
		p := buildPlan(v, o)
		if p.Warn != "" || p.Pool != planPool+1 || p.Net < 12*o.Monthly {
			t.Fatalf("必選股沒納入或收入不足：%s，候選 %d 檔，年領 %.2f", p.Warn, p.Pool, p.Net)
		}
		checkRounded(t, p.portfolio, o, o.Spread)
		got := 0
		for _, h := range p.Holdings {
			if h.Code == "0056" {
				got = h.Shares
			}
		}
		if got != o.Required["0056"] {
			t.Fatalf("低殖利率必選股預期只買 %d 股，得到 %d 股", o.Required["0056"], got)
		}
		return p
	}
	p := check()
	if p.AutoCapital != auto.Capital {
		t.Fatalf("比較基準錯誤：%v / %v，預期 %v", p.Capital, p.AutoCapital, auto.Capital)
	}
	o.Required["0056"] = 10
	if more := check(); more.Capital <= p.Capital {
		t.Fatal("提高低殖利率必選股的最低股數後，未重新計算本金")
	}
	o.Monthly = 200
	p = check()
	for _, c := range p.Compare {
		o.Spread = c.Spread
		if other := check(); c.Capital != other.Capital {
			t.Fatalf("至少分散 %d 檔的比較本金不符", c.Spread)
		}
	}
	o.Required = nil
	o.Monthly, o.Spread = 100, 3
	if reset := buildPlan(v, o); reset.Capital != auto.Capital || reset.AutoCapital != 0 {
		t.Fatal("解除必選後沒有還原自動配置")
	}
}

func TestRequiredConflicts(t *testing.T) {
	v := requiredView()
	o := PlanOpts{Monthly: 100, Years: 3, Spread: 2, NHI: nhiAvoid, Kind: "股票", Required: map[string]int{"0056": 10, "0000": 1, "1000": 20000}}
	p := buildPlan(v, o)
	for _, reason := range []string{"0000", "0056", "類型", "1000", "19999"} {
		if !strings.Contains(p.Warn, reason) || len(p.Holdings) != 0 {
			t.Fatalf("有衝突時應停止配置並顯示原因 %q，得到 %s", reason, p.Warn)
		}
	}
	o.Kind = ""
	o.Required = map[string]int{"0056": 1}
	v = requiredView()
	v.Rows[planPool].byYear[2024].Cash = 0
	if p := buildPlan(v, o); len(p.Holdings) != 0 || !strings.Contains(p.Warn, "沒配現金") {
		t.Fatalf("歷史配息不足時不可略過必選股：%s", p.Warn)
	}
}

func TestRequiredPlanAPI(t *testing.T) {
	app := &App{addr: "127.0.0.1:8787"}
	app.view.Store(requiredView())
	routes := app.routes()
	req := func(params string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/plan?monthly=30000&years=3&"+params, nil))
		return w
	}
	w := req("required=0056%3A100%2C1001")
	var p Plan
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil || p.AutoCapital <= 0 || p.Required["0056"] != 100 {
		t.Fatalf("必選股 API 回應異常：%d，%s", w.Code, p.Warn)
	}
	checkRounded(t, p.portfolio, p.PlanOpts, p.Spread)
	if w := req("required=0056&exclude=0056"); w.Code != http.StatusBadRequest {
		t.Fatalf("必選與排除衝突卻回傳 %d", w.Code)
	}

	// 網頁只拿前 30 檔候選（按「再顯示」時用 shown 加大），全部的檔數在 matched。
	codes := func(params string) ([]string, int) {
		t.Helper()
		var p Plan
		if w := req(params); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatalf("%s 回應異常：%d", params, w.Code)
		}
		var out []string
		for _, c := range p.Candidates {
			out = append(out, c.Code)
		}
		return out, p.Matched
	}
	all, matched := codes("shown=100000")
	if len(all) != matched || matched <= candidatesShown {
		t.Fatalf("全部候選 %d 檔，matched 是 %d", len(all), matched)
	}
	for params, want := range map[string]int{"": candidatesShown, "shown=-5": candidatesShown, "shown=x": candidatesShown, "shown=60": 60} {
		got, n := codes(params)
		if n != matched || !slices.Equal(got, all[:want]) {
			t.Fatalf("%q 應回傳前 %d 檔、matched %d，得到 %d 檔、matched %d", params, want, matched, len(got), n)
		}
	}
}

func TestPlanKey(t *testing.T) {
	base := PlanOpts{Monthly: 100, Years: 5, Spread: 5, NHI: nhiDeduct, Exclude: map[string]bool{"A": true}}
	same := base
	same.Monthly, same.Spread = 999, 20
	if base.planKey() != same.planKey() {
		t.Fatal("月領目標或分散檔數不該影響快取鍵")
	}
	empty, none := base, base
	empty.Exclude, empty.Required = map[string]bool{}, map[string]int{}
	none.Exclude = nil
	if empty.planKey() != none.planKey() {
		t.Fatal("空的排除或必選清單要跟沒有清單一樣")
	}
	changes := []func(*PlanOpts){
		func(o *PlanOpts) { o.EveryMonth = true },
		func(o *PlanOpts) { o.Years = 3 },
		func(o *PlanOpts) { o.Kind = "ETF" },
		func(o *PlanOpts) { o.KeepLoss = true },
		func(o *PlanOpts) { o.KeepUneven = true },
		func(o *PlanOpts) { o.CountEq = true },
		func(o *PlanOpts) { o.NHI = nhiAvoid },
		func(o *PlanOpts) { o.Exclude = map[string]bool{"A:true B": true} },
		func(o *PlanOpts) { o.Exclude = map[string]bool{"A": true, "B": true} },
		func(o *PlanOpts) { o.Required = map[string]int{"0056": 1} },
		func(o *PlanOpts) { o.Required = map[string]int{"0056": 2} },
	}
	seen := map[string]int{base.planKey(): -1}
	for i, change := range changes {
		o := base
		change(&o)
		if j, dup := seen[o.planKey()]; dup {
			t.Fatalf("第 %d 個設定和第 %d 個的快取鍵一樣", i, j)
		}
		seen[o.planKey()] = i
	}
}
