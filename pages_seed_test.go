//go:build !js

package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestMarketSeedRoundTrip(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := openStore(":memory:")
	check(err)
	defer st.Close()
	stock := Row{Market: twse.label, Code: "2330", Kind: "股票", Close: 99, HasClose: true}
	etf := Row{Market: tpex.label, Code: "00679B", Kind: "ETF", Close: 20, HasClose: true}
	check(st.SaveSnapshot("2025-06-05", []Row{stock}))
	stock.Close = 111
	check(st.SaveSnapshot("2026-01-05", []Row{stock}))
	check(st.SaveSnapshot("2025-12-31", []Row{etf}))
	first, last := mustDay("2025-01-01"), mustDay("2025-12-31")
	ex := mustDay("2025-06-06")
	check(st.SaveResults(twse.label, 2025, first, last, []Event{
		{Market: stock.Market, Code: stock.Code, Date: ex, Mixed: true, Cash: 4},
	}))
	check(st.SaveResults(twse.label, 2026, mustDay("2026-01-01"), mustDay("2026-01-05"), nil))
	check(st.SaveResults(tpex.label, 2025, first, last, []Event{
		{Market: etf.Market, Code: etf.Code, Date: ex, Cash: 1, PreClose: 20},
	}))
	check(st.SaveDetail(Pending{stock.Code, ex}, 2.5, 15, nil))
	check(st.SaveAnnounces(twse.label, "2026-01-05", []Announce{
		{Market: stock.Market, Code: stock.Code, Date: mustDay("2026-02-02"), Cash: 1.1},
	}))
	check(st.SaveDists([]ETFDist{{Code: etf.Code, Date: day(ex), Pay: "2025-06-30", Amount: 1,
		Mix: &DistMix{Dividend: 85, Equalization: 15}}}))
	check(st.SetMeta("dist_through", "2026-01-05"))

	const secret = "僅限本機的私人紀錄"
	check(st.SetMeta("private", secret))
	check(st.SaveDetail(Pending{"9999", ex}, 0, 0, errors.New(secret)))
	_, err = st.db.Exec("INSERT INTO run(started, status, message) VALUES (?, 'failed', ?)", stamp(), secret)
	check(err)
	dir := t.TempDir()
	path, db := filepath.Join(dir, "行情.json.gz"), filepath.Join(dir, "還原.db")
	check(writeMarketSeed(st, path))
	if writeMarketSeed(st, path) == nil {
		t.Fatal("不應覆寫既有行情檔")
	}
	compressed, err := os.ReadFile(path)
	check(err)
	z, err := gzip.NewReader(bytes.NewReader(compressed))
	check(err)
	data, err := io.ReadAll(z)
	check(err)
	check(z.Close())
	if !json.Valid(data) || bytes.Contains(data, []byte(secret)) {
		t.Fatal("公開行情格式不符或含有私人資訊")
	}
	check(restoreMarketSeed(path, db))
	if restoreMarketSeed(path, db) == nil {
		t.Fatal("不應覆寫既有資料庫")
	}
	restored, err := openStore(db)
	check(err)
	defer restored.Close()
	before, err := buildView(st, 5)
	check(err)
	after, err := buildView(restored, 5)
	check(err)
	if after == nil || !reflect.DeepEqual(before.Rows, after.Rows) || !reflect.DeepEqual(before.Dates, after.Dates) ||
		!reflect.DeepEqual(before.cov, after.cov) || restored.Meta("dist_through") != "2026-01-05" {
		t.Fatal("還原後的行情、配股、預告、ETF 配息或抓取進度不一致")
	}
	trend, err := restored.Trend(stock.Code)
	check(err)
	if len(trend) != 2 || trend[0].Close == nil || *trend[0].Close != 99 {
		t.Fatal("未保留歷史走勢")
	}
	run, err := restored.LastRun(false)
	check(err)
	if run != nil || restored.Meta("private") != "" {
		t.Fatal("還原了本機執行紀錄或設定")
	}
}

func TestMarketSeedRejectsInvalidInput(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "新資料庫.db")
	seed := marketSeed{Version: marketSeedVersion, Snapshots: map[string][]Row{
		"2026-01-05": {{Market: twse.label, Code: "2330", Kind: "股票"}},
	}}
	encode := func() []byte {
		t.Helper()
		var buf bytes.Buffer
		z := gzip.NewWriter(&buf)
		if err := errors.Join(json.NewEncoder(z).Encode(seed), z.Close()); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	valid := encode()
	reject := func(data []byte) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "行情.gz")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if restoreMarketSeed(path, db) == nil {
			t.Fatal("接受了不合格式的行情檔")
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("失敗後留下資料庫或暫存檔：%v，%v", entries, err)
		}
	}
	reject(valid[:len(valid)-1])
	reject(append(valid, valid...))
	seed.DistThrough = "2026-02-30"
	reject(encode())
	seed.DistThrough = ""
	seed.Coverage = map[string]map[int]time.Time{twse.label: {2025: mustDay("2026-01-05")}}
	reject(encode())
	seed.Coverage = nil
	seed.Version++
	reject(encode())
}
