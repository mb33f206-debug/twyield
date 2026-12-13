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

func TestTransferredCodeListedOnce(t *testing.T) {
	// 一個市場的快照還停在轉換之前，兩個市場的最新快照都列著同一個代號。總表先列上市，所以兩種方向都要測，
	// 而且要分開建資料庫：放在同一個資料庫，兩個市場的最新收盤日會一樣，就不會有重複的代號。
	for _, c := range []struct{ stale, fresh string }{
		{tpex.label, twse.label}, // 上櫃轉上市
		{twse.label, tpex.label}, // 上市轉上櫃（或上市的快照比較舊）
	} {
		st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveSnapshot("2026-12-01", []Row{{Market: c.stale, Kind: "股票", Code: "6000", Name: "舊", Close: 10, HasClose: true}}); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveSnapshot("2026-12-11", []Row{{Market: c.fresh, Kind: "股票", Code: "6000", Name: "新", Close: 12, HasClose: true}}); err != nil {
			t.Fatal(err)
		}
		view, err := buildView(st, 3)
		st.Close()
		if err != nil {
			t.Fatal(err)
		}
		if r := view.Rows[view.byCode["6000"]]; len(view.Rows) != 1 || r.Market != c.fresh || r.Name != "新" {
			t.Fatalf("%s 轉 %s：應只留收盤日較新的一筆，共 %d 筆，留下 %s %s", c.stale, c.fresh, len(view.Rows), r.Market, r.Name)
		}
	}
}

func TestPhantomAnnounceDropped(t *testing.T) {
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SaveSnapshot("2026-12-11", []Row{{Market: twse.label, Kind: "股票", Code: "1234", Close: 50, HasClose: true}}); err != nil {
		t.Fatal(err)
	}
	// 11/20 的預告後來改到 12/8，但程式在那段期間沒開，11/20 這筆一直留在預告表裡。
	anns := []Announce{
		{Code: "1234", Market: twse.label, Date: mustDay("2026-11-20"), Cash: 2},
		{Code: "1234", Market: twse.label, Date: mustDay("2026-12-08"), Cash: 2},
		{Code: "1234", Market: twse.label, Date: mustDay("2026-12-11"), Cash: 1}, // 計算結果表還沒抓到這一天
	}
	if err := st.SaveAnnounces(twse.label, "2026-11-01", anns); err != nil {
		t.Fatal(err)
	}
	events := []Event{{Code: "1234", Market: twse.label, Date: mustDay("2026-12-08"), Cash: 2, PreClose: 50}}
	if err := st.SaveResults(twse.label, 2026, mustDay("2026-01-01"), mustDay("2026-12-10"), events); err != nil {
		t.Fatal(err)
	}
	view, err := buildView(st, 3)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range view.Rows[view.byCode["1234"]].divs {
		got = append(got, d.Date+"/"+d.Source)
	}
	if len(got) != 2 || got[0] != "2026-12-08/兩者" || got[1] != "2026-12-11/預告表" {
		t.Fatalf("改期留下的預告不能當成配息，結果表還沒抓到的要留著：%v", got)
	}
}
