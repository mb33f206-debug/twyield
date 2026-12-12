//go:build !js

package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestExportPagesMatchesAPI(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	st, err := openStore(":memory:")
	check(err)
	defer st.Close()

	// 兩個市場共用 00 分組，其中一檔有兩天走勢、兩筆除息與一筆配息來源。
	rows := []Row{
		{Market: twse.label, Kind: "ETF", Code: "0050", Name: "測試甲", Close: 40, HasClose: true},
		{Market: tpex.label, Kind: "ETF", Code: "00679B", Name: "測試乙"},
		{Market: twse.label, Kind: "股票", Code: "2330", Name: "測試丙"},
	}
	check(st.SaveSnapshot("2026-12-10", rows[:1]))
	rows[0].Close = 42
	check(st.SaveSnapshot("2026-12-11", rows))
	check(st.SaveResults(twse.label, 2026, mustDay("2026-01-01"), mustDay("2026-12-11"), []Event{
		{Code: "0050", Market: twse.label, Date: mustDay("2026-01-05"), Cash: 1, PreClose: 38},
		{Code: "0050", Market: twse.label, Date: mustDay("2026-06-05"), Cash: 2, PreClose: 40},
		{Code: "2330", Market: twse.label, Date: mustDay("2026-07-06"), Cash: 3, Mixed: true},
	}))
	check(st.SaveDists([]ETFDist{{Code: "0050", Date: "2026-06-05", Amount: 2, Mix: &DistMix{Dividend: 100}}}))
	const private = "不可公開的本機資訊"
	check(st.SetMeta("private", private))
	_, err = st.db.Exec(`INSERT INTO run (started, status, message) VALUES (?, 'failed', ?)`, stamp(), private)
	check(err)
	v, err := buildView(st, 5)
	check(err)
	dir := filepath.Join(t.TempDir(), "網站")
	check(exportPages(st, v, dir))
	site := os.DirFS(dir)
	read := func(name string) []byte {
		t.Helper()
		data, err := fs.ReadFile(site, name)
		check(err)
		return data
	}

	var files []string
	check(fs.WalkDir(site, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
			if bytes.Contains(read(path), []byte(private)) {
				t.Errorf("%s 含有本機資訊", path)
			}
		}
		return err
	}))
	want := []string{"data/history.csv", "data/main.csv", "data/planner.bin", "data/status.json",
		"data/stocks/00.json", "data/stocks/23.json", "data/view.json", "index.html", "pages.js", "planner-worker.js"}
	if !slices.Equal(files, want) {
		t.Fatalf("匯出檔案不符：%v", files)
	}
	index := read("index.html")
	if bytes.Contains(index, []byte("<!--TWYIELD_PAGES-->")) || bytes.Count(index, []byte(`<script src="./pages.js"></script>`)) != 1 {
		t.Error("首頁未正確載入靜態網站程式")
	}
	for _, file := range []string{"pages.js", "planner-worker.js"} {
		src, err := webFS.ReadFile("web/" + file)
		check(err)
		if !bytes.Equal(read(file), src) {
			t.Errorf("%s 內容不符", file)
		}
	}

	app := &App{st: st}
	app.view.Store(v)
	handler := app.routes()
	api := func(path string) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("%s 回傳 HTTP %d", path, rec.Code)
		}
		return rec.Body.Bytes()
	}
	for file, path := range map[string]string{
		"data/view.json": "/api/view", "data/main.csv": "/api/csv/main", "data/history.csv": "/api/csv/history",
	} {
		if !bytes.Equal(read(file), api(path)) {
			t.Errorf("%s 與 %s 不一致", file, path)
		}
	}
	var status, local map[string]json.RawMessage
	check(json.Unmarshal(read("data/status.json"), &status))
	check(json.Unmarshal(api("/api/status"), &local))
	if len(status) != 5 {
		t.Fatalf("網站狀態欄位不符：%s", read("data/status.json"))
	}
	var published time.Time
	check(json.Unmarshal(status["publishedAt"], &published))
	for _, key := range []string{"viewBuilt", "dataDate", "coverage", "details"} {
		if !bytes.Equal(status[key], local[key]) {
			t.Errorf("網站狀態 %s 與本機不一致", key)
		}
	}
	for _, row := range rows {
		var stocks map[string]json.RawMessage
		check(json.Unmarshal(read("data/stocks/"+row.Code[:2]+".json"), &stocks))
		if !bytes.Equal(stocks[row.Code], bytes.TrimSpace(api("/api/stock?code="+row.Code))) {
			t.Errorf("%s 的個股資料與本機不一致", row.Code)
		}
		var detail struct {
			Divs  []Div
			Dists []ETFDist
			Trend []Point
		}
		check(json.Unmarshal(stocks[row.Code], &detail))
		if detail.Divs == nil || detail.Dists == nil {
			t.Errorf("%s 的配息與組成欄位應一律為陣列", row.Code)
		}
		if row.Code == "0050" && (len(detail.Divs) != 2 || detail.Divs[0].Cash != 2 || len(detail.Dists) != 1 ||
			len(detail.Trend) != 2 || detail.Trend[0].Date != "2026-12-10") {
			t.Error("配息應由新到舊，走勢應由舊到新，並保留來源組成")
		}
	}
	planner, err := readPlannerData(bytes.NewReader(read("data/planner.bin")))
	check(err)
	if len(planner.Rows) != len(rows) || planner.DataDate != v.DataDate {
		t.Error("存股規劃的資料和總表不一致")
	}
}

func TestExportPagesProtectsOutput(t *testing.T) {
	st, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SaveSnapshot("2026-12-11", []Row{{Market: twse.label, Kind: "股票", Code: "2330"}}); err != nil {
		t.Fatal(err)
	}
	v, err := buildView(st, 5)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, code := range []string{"", "0", "../", "0\\1", "00/惡意路徑", "C:"} {
		v.Rows[0].Code = code
		if err := exportPages(st, v, dir); err == nil {
			t.Errorf("不應接受代號 %q", code)
		}
	}
	v.Rows[0].Code = "2330"
	if err := exportPages(st, v, dir); err != nil {
		t.Fatal(err)
	}
	// 即使沒有同名檔案也不能混入既有內容，避免將私人資料一併發佈。
	dir = t.TempDir()
	private := filepath.Join(dir, "本機筆記.txt")
	if err := os.WriteFile(private, []byte("保留"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := exportPages(st, v, dir); err == nil {
		t.Fatal("不應匯出到非空目錄")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "本機筆記.txt" {
		t.Fatalf("更動了原有目錄：%v，%v", entries, err)
	}
}
