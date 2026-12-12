package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestETFMarketSnapshotWindow(t *testing.T) {
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 上市已跨年，上櫃還停在年底前，快照裡留有上次算出的 ETF 數字。
	if err := st.SaveSnapshot("2027-01-04", []Row{{Market: twse.label, Kind: "股票", Code: "1000"}}); err != nil {
		t.Fatal(err)
	}
	etf := Row{Market: tpex.label, Kind: "ETF", Code: "0012", Close: 20, HasClose: true,
		Yield: 99, HasYield: true, Div: "99", Times: "9", Basis: "近 12 個月配息"}
	if err := st.SaveSnapshot("2026-12-30", []Row{etf}); err != nil {
		t.Fatal(err)
	}
	view, err := buildView(st, 3)
	if err != nil {
		t.Fatal(err)
	}
	row := view.Rows[view.byCode[etf.Code]]
	if row.Yield != nil || row.Div != "" || row.Times != "" || row.Basis != "配息資料還沒抓齊" {
		t.Fatal("資料未齊時仍沿用舊的 ETF 數字")
	}
	if err := st.SaveETFYields(view); err != nil {
		t.Fatal(err)
	}

	// 兩筆配息分別是上櫃近三年、近一年的第一天。
	for year := 2023; year <= 2026; year++ {
		from := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
		to := time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
		if year == 2026 {
			to = mustDay("2026-12-30")
		}
		var events []Event
		if year == 2023 || year == 2025 {
			events = []Event{{Market: etf.Market, Code: etf.Code, Date: to, Cash: 3, PreClose: 20}}
		}
		if err := st.SaveResults(etf.Market, year, from, to, events); err != nil {
			t.Fatal(err)
		}
	}
	view, err = buildView(st, 3)
	if err != nil {
		t.Fatal(err)
	}
	row = view.Rows[view.byCode[etf.Code]]
	if view.Years[0] != 2027 || row.years[0].Year != 2027 || row.years[1].Covered {
		t.Fatal("跨年後應沿用全市場的年度欄位，上櫃 2026 年仍缺最後一天")
	}
	if row.Yield == nil || !near(*row.Yield, 15) || row.Div != "3" || row.Times != "1" || row.Basis != "近 12 個月配息" {
		t.Fatal("ETF 近一年配息應以自己的收盤日計算")
	}
	if row.AvgCash[0] == nil || !near(*row.AvgCash[0], 2) || row.AvgYield[0] == nil || !near(*row.AvgYield[0], 10) {
		t.Fatal("近三年平均未包含上櫃資料視窗的第一天")
	}
}
