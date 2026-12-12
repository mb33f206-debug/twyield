//go:build !js

package main

// update.go — 每日更新：抓當天快照與預告表，補抓歷年計算結果表與 ETF 配息組成，最後重新計算。

import (
	"errors"
	"fmt"
	"log"
	"time"
)

type UpdateOpts struct {
	Years      int // 歷年資料抓幾年
	TwseBudget int // 每次更新最多對 www.twse.com.tw 送幾個請求（它的防爬蟲很敏感）
}

type UpdateResult struct {
	DataDate string
	Status   string // ok / partial / failed
	Notes    []string
	View     *View
}

func runUpdate(st *Store, o UpdateOpts) UpdateResult {
	var res UpdateResult
	note := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		log.Print("⚠ " + msg)
		res.Notes = append(res.Notes, msg)
	}

	// ---------- 1. 當天快照（全部走 OpenAPI，不會被封鎖） ----------
	dates := map[string]time.Time{}
	var end time.Time
	for _, m := range markets {
		log.Printf("抓取%s收盤資料…", m.label)
		rows, d, err := fetchSnapshot(m)
		if err == nil {
			err = st.SaveSnapshot(day(d), rows)
		}
		if err != nil {
			note("%v", err)
			// 快照失敗時沿用這個市場的資料日期，預告表才不會保留已取消的事件。
			last, err := st.latestSnapshotDate(m.label)
			if err != nil {
				note("讀取%s上次收盤日期失敗：%v", m.label, err)
			}
			dates[m.label] = mustDay(last)
			continue
		}
		dates[m.label] = d
		if d.After(end) {
			end = d
		}
	}
	if end.IsZero() {
		res.Status = "failed"
		return res
	}
	res.DataDate = day(end)

	// ---------- 2. 除權除息預告表 ----------
	for _, m := range markets {
		date := dates[m.label]
		if date.IsZero() {
			continue
		}
		log.Printf("抓取%s除權除息預告表…", m.label)
		list, err := fetchAnnounces(m)
		if err == nil {
			err = st.SaveAnnounces(m.label, day(date), list)
		}
		if err != nil {
			note("%v", err)
		}
	}

	// ---------- 3. 歷年除權除息計算結果表 ----------
	cov, err := st.Coverage()
	if err != nil {
		note("讀取抓取進度失敗：%v", err)
	}
	firstYear := end.Year() - o.Years // 多抓一年，才涵蓋得到近 N 年視窗的開頭
	for _, m := range markets {
		date := dates[m.label]
		if date.IsZero() {
			continue
		}
		budget := -1 // 不限
		if m.budgeted {
			budget = o.TwseBudget
		}
		pending, blocked := 0, false
		// 從今年往回抓：近幾年的資料先到齊，近 3 年、近 5 年的數字就能先算出來。
		for y := date.Year(); y >= firstYear; y-- {
			from := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
			to := time.Date(y, 12, 31, 0, 0, 0, 0, time.UTC)
			if to.After(date) {
				to = date
			}
			if t, ok := cov[m.label][y]; ok && !t.Before(to) {
				continue // 已經有了
			}
			if blocked || budget == 0 {
				pending++
				continue
			}
			log.Printf("抓取%s %d 年除權除息計算結果表…", m.label, y)
			b, err := m.get(from, to)
			if budget > 0 {
				budget--
			}
			var ev []Event
			if err == nil {
				ev, err = m.parse(b, m.label)
			}
			if err == nil && len(ev) == 0 && (y < date.Year() || st.HasResults(m.label, from, to)) {
				err = errors.New("回傳沒有資料，但之前有抓到，不合理，先不存")
			}
			if err == nil {
				err = st.SaveResults(m.label, y, from, to, ev)
			}
			if err != nil {
				pending++
				if errors.Is(err, errBlocked) {
					blocked = true // 這次不再對它送請求，免得被封更久
					note("%s：%v", m.label, err)
				} else {
					note("%s %d 年除權除息資料：%v", m.label, y, err)
				}
			}
		}
		if pending > 0 {
			note("%s歷年資料還差 %d 年，稍後自動補抓", m.label, pending)
		}
	}

	// ---------- 4. ETF 配息組成（集保基金資訊觀測站） ----------
	// 第一次抓近三年；之後只抓最近兩個月到未來半年（金額和預估組成在除息前就會公告）。
	// 從上次成功抓到的資料日期往前兩個月開始，程式關了很久也不會漏掉中間公告的。
	from := time.Date(end.Year()-2, 1, 1, 0, 0, 0, 0, time.UTC)
	if last := st.Meta("dist_through"); last != "" {
		from = mustDay(last).AddDate(0, -2, 0)
	}
	log.Print("抓取 ETF 配息組成…")
	dists, err := fetchETFDists(from, end.AddDate(0, 6, 0))
	if err == nil {
		err = st.SaveDists(dists)
	}
	if err == nil {
		err = st.SetMeta("dist_through", day(end))
	}
	if err != nil {
		note("%v", err)
	}

	// ---------- 5. 重新計算 ----------
	v, err := buildView(st, o.Years)
	if err == nil && v != nil {
		err = st.SaveETFYields(v)
	}
	if err != nil {
		note("計算失敗：%v", err)
	}
	res.View = v
	res.Status = "ok"
	if len(res.Notes) > 0 {
		res.Status = "partial"
	}
	return res
}
