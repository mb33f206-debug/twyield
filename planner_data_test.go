//go:build !js

package main

import (
	"bytes"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func plannerTestView(t *testing.T) *View {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := openStore(":memory:")
	check(err)
	defer st.Close()
	check(st.SaveSnapshot("2026-01-02", []Row{
		{Code: "0010", Kind: "ETF", Market: twse.label, Close: 30.1, HasClose: true, Name: "月配測試"},
		{Code: "0020", Kind: "ETF", Market: twse.label, Close: 20, HasClose: true, Name: "季配測試"},
		{Code: "1000", Kind: "股票", Market: twse.label, Close: 28.3, HasClose: true, Name: "配股測試"},
		{Code: "2000", Kind: "股票", Market: twse.label, Close: 52, HasClose: true, Name: "轉上市測試"},
	}))
	// 上櫃收盤日仍在前一年。結果表已抓到年底，但最後一天的金額不能算進該列年度資料。
	check(st.SaveSnapshot("2025-12-30", []Row{
		{Code: "3000", Kind: "股票", Market: tpex.label, Close: 20, HasClose: true, Name: "跨年測試"},
	}))
	var dists []ETFDist
	for year := 2016; year <= 2025; year++ {
		date := func(m time.Month, d int) time.Time { return time.Date(year, m, d, 0, 0, 0, 0, time.UTC) }
		var events []Event
		for m := time.January; m <= time.December; m++ {
			d := date(m, 10)
			events = append(events, Event{Code: "0010", Market: twse.label, Date: d, Cash: 0.15, PreClose: 29.9})
			dists = append(dists, ETFDist{Code: "0010", Date: day(d), Amount: 0.15,
				Mix: &DistMix{Dividend: 60, Interest: 5, Equalization: 20, Capital: 15}})
		}
		// 季配：月初除息、同一個月月底發放，入帳月份要用發放日（不是除息的下個月）。
		for _, m := range []time.Month{time.March, time.June, time.September, time.December} {
			d := date(m, 3)
			events = append(events, Event{Code: "0020", Market: twse.label, Date: d, Cash: 0.3, PreClose: 20})
			dists = append(dists, ETFDist{Code: "0020", Date: day(d), Pay: day(date(m, 28)), Amount: 0.3,
				Mix: &DistMix{Dividend: 100}})
		}
		events = append(events, Event{Code: "1000", Market: twse.label, Date: date(4, 5), Cash: 2.1, PreClose: 30},
			Event{Code: "1000", Market: twse.label, Date: date(8, 8), Stock: 0.05, PreClose: 27})
		if year >= 2024 {
			events = append(events, Event{Code: "2000", Market: twse.label, Date: date(5, 5), Cash: 3, PreClose: 50})
		}
		check(st.SaveResults(twse.label, year, date(1, 1), date(12, 31), events))
		if year >= 2023 {
			events = []Event{{Code: "3000", Market: tpex.label, Date: date(12, 31), PreClose: 20, Cash: 1.5}}
			if year == 2023 {
				events = append(events, Event{Code: "2000", Market: tpex.label, Date: date(5, 5), Cash: 3, PreClose: 50})
			}
			check(st.SaveResults(tpex.label, year, date(1, 1), date(12, 31), events))
		}
	}
	check(st.SaveDists(dists))
	check(st.SaveAnnounces(twse.label, "2026-01-02", []Announce{
		{Code: "0010", Market: twse.label, Date: mustDay("2026-01-10"), Cash: 0.18},
	}))
	v, err := buildView(st, 10)
	check(err)
	return v
}

func TestPlannerDataRoundTrip(t *testing.T) {
	v := plannerTestView(t)
	// 即使本機曾有試算紀錄，匯出時也不能帶出必選或排除條件。
	buildPlan(v, PlanOpts{Monthly: 1234, Years: 3, Spread: 1, Required: map[string]int{"PRIVATE": 1}})
	var data bytes.Buffer
	if err := writePlannerData(&data, v); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(data.String(), "PRIVATE") {
		t.Fatal("匯出資料含有使用者的試算條件")
	}
	got, err := readPlannerData(&data)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range v.Rows {
		if !reflect.DeepEqual(got.Rows[i].byYear, row.byYear) || !reflect.DeepEqual(got.Rows[i].mkts, row.mkts) {
			t.Fatalf("%s 的年度統計或市場清單與本機不符", row.Code)
		}
	}
	for _, query := range []string{
		"monthly=1000&years=1&k=1&required=3000%3A100",
		"monthly=30000&years=3&k=2",
		"monthly=5000&years=3&k=1",
		"monthly=500&years=5&k=1&mode=every&nhi=avoid&kind=ETF",
		"monthly=10000&years=10&k=1&required=1000%3A300&countEq=true",
		"monthly=1000&years=3&k=1&exclude=0010&keepUneven=1&keepLoss=1",
	} {
		q, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		o, err := planOpts(q, v.PaidYears)
		if err != nil {
			t.Fatal(err)
		}
		want := buildPlan(v, o)
		if want.Warn != "" || want.Capital <= 0 {
			t.Fatalf("%s 沒有產生有效的本機試算結果：%s", query, want.Warn)
		}
		for _, c := range want.Candidates {
			if c.Code == "0020" && !slices.Equal(c.Months, []int{3, 6, 9, 12}) {
				t.Fatalf("%s：季配 ETF 的入帳月份應依發放日，得到 %v", query, c.Months)
			}
		}
		if !reflect.DeepEqual(buildPlan(got, o), want) {
			t.Fatalf("還原後試算結果與本機不符，條件為 %s", query)
		}
	}
}

func TestPlannerDataInvalid(t *testing.T) {
	for _, raw := range []string{"", "{}", `{"version":1}`, `{"version":999}`, "不是行情資料"} {
		if _, err := readPlannerData(strings.NewReader(raw)); err == nil {
			t.Fatalf("接受了無效的試算資料 %q", raw)
		}
	}
}
