//go:build !js

package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// 匯出時不啟動排程或更新資料表。整個匯出使用同一個 SQLite 讀取快照。
func exportSnapshot(path string, years int, dir, seed string) error {
	if seed != "" {
		target, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		filename, err := filepath.Abs(seed)
		if err != nil {
			return err
		}
		if rel, err := filepath.Rel(target, filename); err == nil && filepath.IsLocal(rel) {
			return errors.New("請將公開行情壓縮檔放在網站目錄以外")
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(abs), "/"), RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(10000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("BEGIN"); err != nil {
		return err
	}
	defer db.Exec("ROLLBACK")
	st := &Store{db: db, path: path}
	v, err := buildView(st, years)
	if err != nil {
		return err
	}
	if err := exportPages(st, v, dir); err != nil {
		return err
	}
	if seed != "" {
		return writeMarketSeed(st, seed)
	}
	return nil
}

// stockData 供 /api/stock 和靜態網站共用，兩邊的配息排序及空陣列要一致。
func stockData(st *Store, v *View, row ViewRow) (map[string]any, error) {
	trend, err := st.Trend(row.Code)
	if err != nil {
		return nil, err
	}
	// 沒有配息時要輸出 []。row.divs 是舊到新，複製後再反轉，避免改到規劃用的資料。
	divs := append([]Div{}, row.divs...)
	slices.Reverse(divs)
	dists := append([]ETFDist{}, row.dists...)
	return map[string]any{"row": row, "years": row.years, "divs": divs, "dists": dists, "trend": trend,
		"wins": v.Wins, "paidYears": v.PaidYears}, nil
}

// exportPages 只輸出公開的行情與網站檔案。執行紀錄可能包含本機路徑或其他錯誤細節，不匯出。
func exportPages(st *Store, v *View, dir string) error {
	if v == nil || len(v.Rows) == 0 {
		return errors.New("沒有可匯出的行情資料")
	}
	groups := make(map[string][]int)
	for i, row := range v.Rows {
		// 前兩碼會成為檔名，代號只接受數字和大寫英文字母。
		if len(row.Code) < 2 || strings.Trim(row.Code, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			return fmt.Errorf("證券代號 %q 無法用來匯出個股資料", row.Code)
		}
		prefix := row.Code[:2]
		groups[prefix] = append(groups[prefix], i)
	}

	index, err := webFS.ReadFile("web/index.html")
	if err != nil {
		return err
	}
	marker := []byte("<!--TWYIELD_PAGES-->")
	if !bytes.Contains(index, marker) {
		return errors.New("web/index.html 缺少靜態網站標記 <!--TWYIELD_PAGES-->")
	}
	index = bytes.Replace(index, marker, []byte(`<script src="./pages.js"></script>`), 1)

	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("輸出目錄 %q 已有檔案，請指定空目錄", dir)
	}
	if err := root.MkdirAll("data/stocks", 0755); err != nil {
		return err
	}
	// 即使檢查空目錄後又出現同名檔案，也不要覆寫。
	write := func(name string, output func(io.Writer) error) error {
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			return err
		}
		if err := errors.Join(output(f), f.Close()); err != nil {
			return fmt.Errorf("匯出 %s 失敗：%w", name, err)
		}
		return nil
	}
	writeData := func(name string, data any) error {
		return write(name, func(w io.Writer) error { return json.NewEncoder(w).Encode(data) })
	}
	if err := writeData("data/view.json", v); err != nil {
		return err
	}
	// 每次只保留一組個股的走勢，避免一次載入多年來的全部快照。
	for prefix, indices := range groups {
		stocks := make(map[string]any, len(indices))
		for _, i := range indices {
			row := v.Rows[i]
			data, err := stockData(st, v, row)
			if err != nil {
				return fmt.Errorf("匯出 %s 個股資料失敗：%w", row.Code, err)
			}
			stocks[row.Code] = data
		}
		if err := writeData("data/stocks/"+prefix+".json", stocks); err != nil {
			return err
		}
	}
	if err := write("data/planner.bin", func(w io.Writer) error { return writePlannerData(w, v) }); err != nil {
		return err
	}
	for _, csv := range csvFiles {
		if err := write("data/"+csv.kind+".csv", func(w io.Writer) error { return csv.write(w, v) }); err != nil {
			return err
		}
	}
	status := map[string]any{"dataDate": v.DataDate, "viewBuilt": v.Built, "coverage": v.Coverage, "publishedAt": stamp()}
	if done, failed, total, err := st.DetailProgress(); err == nil {
		status["details"] = map[string]int{"done": done, "failed": failed, "total": total}
	}
	if err := writeData("data/status.json", status); err != nil {
		return err
	}
	writeAsset := func(name string, data []byte) error {
		return write(name, func(w io.Writer) error {
			_, err := w.Write(data)
			return err
		})
	}
	for _, name := range []string{"pages.js", "planner-worker.js"} {
		data, err := webFS.ReadFile("web/" + name)
		if err != nil {
			return err
		}
		if err := writeAsset(name, data); err != nil {
			return err
		}
	}
	return writeAsset("index.html", index)
}
