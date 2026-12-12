//go:build !js

package main

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 初次建置網站時保留公開行情和抓取進度。只選取下列欄位，不搬移資料庫或執行紀錄。
const marketSeedVersion = 1

type marketSeed struct {
	Version     int                          `json:"version"`
	Snapshots   map[string][]Row             `json:"snapshots"` // 依日期分組，保留收盤走勢
	Results     []Event                      `json:"results"`
	Coverage    map[string]map[int]time.Time `json:"coverage"`
	Details     map[string]map[string]Detail `json:"details"`
	Announces   []Announce                   `json:"announces"`
	Dists       map[string][]ETFDist         `json:"dists"`
	DistThrough string                       `json:"dist_through,omitempty"`
}

func writeMarketSeed(st *Store, path string) error {
	s := marketSeed{Version: marketSeedVersion, Snapshots: map[string][]Row{}}
	// 資料庫共用一條連線，先讀完日期、關閉查詢，再逐日取出各市場快照。
	dates, err := st.db.Query("SELECT DISTINCT date FROM snapshot")
	if err != nil {
		return err
	}
	defer dates.Close()
	for dates.Next() {
		var date string
		if err := dates.Scan(&date); err != nil {
			return err
		}
		s.Snapshots[date] = nil
	}
	if err := dates.Err(); err != nil {
		return err
	}
	if len(s.Snapshots) == 0 {
		return errors.New("沒有可以匯出的行情快照")
	}
	for date := range s.Snapshots {
		for _, m := range markets {
			rows, err := st.snapshotRows(date, m.label)
			if err != nil {
				return err
			}
			s.Snapshots[date] = append(s.Snapshots[date], rows...)
		}
	}
	if s.Results, err = st.Results(); err != nil {
		return err
	}
	if s.Coverage, err = st.Coverage(); err != nil {
		return err
	}
	if s.Details, err = st.Details(); err != nil {
		return err
	}
	if s.Announces, err = st.Announces(); err != nil {
		return err
	}
	if s.Dists, err = st.Dists(); err != nil {
		return err
	}
	if d := st.Meta("dist_through"); !mustDay(d).IsZero() {
		s.DistThrough = d
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	z := gzip.NewWriter(f)
	if err := errors.Join(json.NewEncoder(z).Encode(s), z.Close(), f.Close()); err != nil {
		os.Remove(path)
		return fmt.Errorf("寫入公開行情失敗：%w", err)
	}
	return nil
}

// restoreMarketSeed 在同一目錄的暫存資料庫還原，全部成功才建立正式檔名。
func restoreMarketSeed(path, dbPath string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(dbPath + suffix); err == nil {
			return fmt.Errorf("已有資料庫或關聯檔 %q，無法還原", dbPath+suffix)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("公開行情壓縮格式不正確：%w", err)
	}
	defer z.Close()
	// 限制解壓大小，讀到結尾以驗證 gzip 校驗碼，也拒絕尾端多出的 JSON。
	limited := &io.LimitedReader{R: z, N: 512 << 20}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	var s marketSeed
	if err := dec.Decode(&s); err != nil {
		return fmt.Errorf("讀取公開行情失敗：%w", err)
	}
	if dec.Decode(new(any)) != io.EOF || limited.N == 0 || s.Version != marketSeedVersion || len(s.Snapshots) == 0 {
		return errors.New("公開行情檔案不完整、過大或版本不符")
	}
	dir, err := filepath.Abs(filepath.Dir(dbPath))
	if err != nil {
		return err
	}
	if strings.Contains(dir, "?") {
		return errors.New("資料庫目錄不能含有問號")
	}
	tmp, err := os.CreateTemp(dir, ".twyield-seed-*.db")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Close(); err != nil {
		return err
	}
	st, err := openStore(tmp.Name())
	if err != nil {
		return err
	}
	if err := errors.Join(s.restore(st), st.Close()); err != nil {
		return err
	}
	// 同目錄硬連結保證不覆寫檢查後才出現的同名檔案。
	return os.Link(tmp.Name(), dbPath)
}

func (s *marketSeed) restore(st *Store) error {
	validMarket := func(m string) bool { return m == twse.label || m == tpex.label }
	validCode := func(c string) bool {
		return len(c) >= 2 && strings.Trim(c, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
	}
	validDay := func(t time.Time) bool { return !t.IsZero() && t.Equal(mustDay(day(t))) }
	for date, rows := range s.Snapshots {
		if mustDay(date).IsZero() || len(rows) == 0 {
			return errors.New("行情快照日期錯誤或缺少資料")
		}
		for _, r := range rows {
			if !validMarket(r.Market) || !validCode(r.Code) || (r.Kind != "ETF" && r.Kind != "股票") {
				return errors.New("行情快照的市場、代號或類型錯誤")
			}
		}
		if err := st.SaveSnapshot(date, rows); err != nil {
			return err
		}
	}
	// 結果與涵蓋紀錄分開保存，年初尚無除息事件的市場也能保留進度。
	type period struct {
		market string
		year   int
	}
	groups := map[period][]Event{}
	for market, years := range s.Coverage {
		for year, through := range years {
			if !validMarket(market) || !validDay(through) || through.Year() != year {
				return errors.New("行情涵蓋年度或日期錯誤")
			}
			groups[period{market, year}] = nil
		}
	}
	for _, e := range s.Results {
		if !validMarket(e.Market) || !validCode(e.Code) || !validDay(e.Date) {
			return errors.New("除權息結果格式錯誤")
		}
		key := period{e.Market, e.Date.Year()}
		groups[key] = append(groups[key], e)
	}
	for k, list := range groups {
		from := time.Date(k.year, 1, 1, 0, 0, 0, 0, time.UTC)
		to, covered := s.Coverage[k.market][k.year]
		if !covered {
			to = time.Date(k.year, 12, 31, 0, 0, 0, 0, time.UTC)
		}
		if err := st.SaveResults(k.market, k.year, from, to, list); err != nil {
			return err
		}
		if !covered { // 舊資料庫可能已清除涵蓋紀錄等待補抓，不能將它標成完整。
			if _, err := st.db.Exec("DELETE FROM coverage WHERE market = ? AND year = ?", k.market, k.year); err != nil {
				return err
			}
		}
	}
	for code, byDate := range s.Details {
		for date, d := range byDate {
			if !validCode(code) || mustDay(date).IsZero() {
				return errors.New("權息明細格式錯誤")
			}
			// Details 回傳每股配股數，SaveDetail 寫入的是每千股配股數。
			if err := st.SaveDetail(Pending{code, mustDay(date)}, d.Cash, d.Stock*1000, nil); err != nil {
				return err
			}
		}
	}
	announces := map[string][]Announce{}
	for _, a := range s.Announces {
		if !validMarket(a.Market) || !validCode(a.Code) || !validDay(a.Date) {
			return errors.New("除權息預告格式錯誤")
		}
		announces[a.Market] = append(announces[a.Market], a)
	}
	for market, list := range announces {
		if err := st.SaveAnnounces(market, "", list); err != nil {
			return err
		}
	}
	var dists []ETFDist
	for code, list := range s.Dists {
		for _, d := range list {
			if !validCode(code) || mustDay(d.Date).IsZero() || (d.Pay != "" && mustDay(d.Pay).IsZero()) {
				return errors.New("ETF 配息組成格式錯誤")
			}
			d.Code = code // ETFDist 的 JSON 省略了代號
			dists = append(dists, d)
		}
	}
	if err := st.SaveDists(dists); err != nil {
		return err
	}
	if s.DistThrough == "" {
		return nil
	}
	if mustDay(s.DistThrough).IsZero() {
		return errors.New("ETF 配息組成的抓取日期錯誤")
	}
	return st.SetMeta("dist_through", s.DistThrough)
}
