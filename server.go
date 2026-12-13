//go:build !js

package main

// server.go — 網頁伺服器、API 與每日排程。

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web
var webFS embed.FS

type App struct {
	st      *Store
	opts    UpdateOpts
	at      string // 每日更新時間，例如 18:30
	addr    string // 網頁伺服器位址
	view    atomic.Pointer[View]
	viewMu  sync.Mutex   // 換新 View 時排隊：背景重算和更新同時進行時，舊的不會蓋掉新的
	seenRun atomic.Int64 // 目前的 View 已經包含到哪一次執行紀錄（別的程式跑完更新時要重算）
}

func (a *App) refreshView() {
	a.viewMu.Lock()
	defer a.viewMu.Unlock()
	run, _ := a.st.LastRun(true)
	v, err := buildView(a.st, a.opts.Years)
	if err != nil {
		log.Printf("計算失敗：%v", err)
		return
	}
	if v != nil {
		a.view.Store(v)
	}
	if run != nil {
		a.seenRun.Store(run.ID)
	}
}

func (a *App) performUpdate(run *activeRun) UpdateResult {
	defer run.release()
	log.Print("開始更新")
	res := runUpdate(a.st, a.opts)
	if err := a.st.FinishRun(run.id, res.DataDate, res.Status, strings.Join(res.Notes, "\n")); err != nil {
		log.Printf("寫入執行紀錄失敗：%v", err)
		res.Status = "failed"
		res.Notes = append(res.Notes, "寫入執行紀錄失敗："+err.Error())
	}
	a.viewMu.Lock()
	// 更新途中背景補抓可能已經存了比較新的總表，不要用舊的蓋掉
	if cur := a.view.Load(); res.View != nil && (cur == nil || res.View.Built > cur.Built) {
		a.view.Store(res.View)
	}
	if res.View != nil {
		a.seenRun.Store(run.id)
	}
	a.viewMu.Unlock()
	log.Printf("更新結束：%s，資料日期 %s", res.Status, res.DataDate)
	return res
}

// schedule 每天 at（台灣時間，從午夜起算）跑一次更新；有資料沒抓齊時每 30 分鐘補抓，一天最多 12 次。
// 程式啟動時如果錯過了今天（或昨天）的排程，會馬上補跑。
func (a *App) schedule(at time.Duration) {
	for {
		now := time.Now().In(taipei)
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, taipei)
		slot := midnight.Add(at) // 最近一次「應該要跑」的時間
		if now.Before(slot) {
			slot = slot.AddDate(0, 0, -1)
		}
		if last, err := a.st.LastRun(true); err == nil && last != nil && last.ID > a.seenRun.Load() {
			a.refreshView()
		}
		// 最多睡 10 分鐘，避免電腦休眠後錯過排程。
		wait := min(10*time.Minute, time.Until(slot.AddDate(0, 0, 1)))
		next, err := a.st.nextUpdate(slot)
		if err == nil && !next.After(now) {
			var run *activeRun
			run, err = a.st.StartRun(slot)
			if run != nil {
				a.performUpdate(run)
				continue
			}
		} else if err == nil {
			wait = min(wait, time.Until(next))
		}
		if errors.Is(err, errUpdating) {
			wait = min(wait, time.Minute)
		} else if err != nil {
			log.Printf("檢查更新排程失敗：%v", err)
		}
		time.Sleep(max(wait, time.Second))
	}
}

// backfillDetails 在背景慢慢補抓上市「權息」的明細，把現金股利拆出來。
// 一次一筆，和其他證交所請求共用 20 秒的間隔；被封鎖就停到冷卻期結束，網路斷了就停 10 分鐘。
func (a *App) backfillDetails() {
	for {
		got, pause := a.fillDetailBatch(25)
		if got > 0 {
			a.refreshView()
		}
		time.Sleep(pause)
	}
}

// 桌面背景作業和單次排程共用相同的節流、錯誤與冷卻處理。
func (a *App) fillDetailBatch(limit int) (int, time.Duration) {
	list, err := a.st.PendingDetails(limit)
	if err != nil || len(list) == 0 {
		return 0, time.Hour
	}
	got, pause := 0, time.Duration(0)
	for _, p := range list {
		cash, stock, err := fetchDetail(p.Code, p.Date)
		var ue *url.Error
		switch {
		case errors.Is(err, errNotSent): // 還在封鎖冷卻中（或排隊時每日更新被擋了），這一筆沒有送出，不算失敗：等冷卻結束
			pause = blockCooldown
		case errors.Is(err, errBlocked):
			// 也算一次失敗：如果是這一筆的頁面本身有問題，試幾次就會換下一筆，不會一直卡在這裡
			if err := a.st.SaveDetail(p, 0, 0, err); err != nil {
				log.Printf("寫入權息明細失敗：%v", err)
			}
			pause = blockCooldown
		case errors.As(err, &ue):
			pause = 10 * time.Minute
		default:
			if err != nil {
				log.Printf("權息明細 %s %s：%v", p.Code, day(p.Date), err)
			}
			if err := a.st.SaveDetail(p, cash, stock, err); err != nil {
				log.Printf("寫入權息明細失敗：%v", err)
			}
			if err == nil {
				got++
			}
		}
		if pause > 0 {
			log.Printf("暫停補抓權息明細 %v：%v", pause, err)
			break
		}
	}
	return got, pause
}

// checkHost 擋掉 Host 不是本機的請求：惡意網頁可以把自己的網域指到 127.0.0.1（DNS rebinding），
// 變成跟這個伺服器同源，就能按「立即更新」、讓證交所封鎖這台電腦。只在監聽本機位址時檢查。
func (a *App) checkHost(h http.Handler) http.Handler {
	host, port, err := net.SplitHostPort(a.addr)
	ip := net.ParseIP(host)
	if err != nil || !(host == "localhost" || ip != nil && ip.IsLoopback()) {
		return h
	}
	ok := map[string]bool{"localhost:" + port: true, "127.0.0.1:" + port: true, "[::1]:" + port: true, a.addr: true}
	if port == "80" { // 瀏覽器在預設埠不會寫 :80
		ok["localhost"], ok["127.0.0.1"], ok["[::1]"] = true, true, true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok[strings.ToLower(r.Host)] {
			http.Error(w, "禁止存取", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	web, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(web))

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		last, _ := a.st.LastRun(false)
		resp := map[string]any{"running": last != nil && last.Status == "running", "lastRun": last, "at": a.at}
		if done, failed, total, err := a.st.DetailProgress(); err == nil {
			resp["details"] = map[string]int{"done": done, "failed": failed, "total": total}
		}
		if v := a.view.Load(); v != nil {
			resp["viewBuilt"] = v.Built
			resp["dataDate"] = v.DataDate
			resp["coverage"] = v.Coverage
		}
		writeJSON(w, resp)
	})

	mux.HandleFunc("GET /api/view", func(w http.ResponseWriter, r *http.Request) {
		v := a.view.Load()
		if v == nil {
			writeJSON(w, map[string]any{"empty": true})
			return
		}
		v.encoded.once.Do(func() {
			b, err := json.Marshal(v)
			if err != nil {
				log.Printf("輸出 JSON 失敗：%v", err)
				return
			}
			v.encoded.json = append(b, '\n') // 跟 json.Encoder（writeJSON、網站匯出）的輸出完全相同
		})
		if v.encoded.json == nil {
			http.Error(w, "輸出 JSON 失敗", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(v.encoded.json)
	})

	mux.HandleFunc("GET /api/stock", func(w http.ResponseWriter, r *http.Request) {
		v := a.view.Load()
		code := r.URL.Query().Get("code")
		i, ok := 0, false
		if v != nil {
			i, ok = v.byCode[code]
		}
		if !ok {
			http.Error(w, "找不到這個代號", http.StatusNotFound)
			return
		}
		resp, err := stockData(a.st, v, v.Rows[i])
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, resp)
	})

	mux.HandleFunc("GET /api/plan", func(w http.ResponseWriter, r *http.Request) {
		v := a.view.Load()
		if v == nil {
			http.Error(w, "還沒有資料", http.StatusNotFound)
			return
		}
		p, err := planResponse(v, r.URL.Query())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, p)
	})

	// 自訂標頭讓別的網站無法用表單或 fetch 觸發更新（跨網站請求帶自訂標頭會被瀏覽器先擋下）。
	mux.HandleFunc("POST /api/update", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Twyield") != "1" {
			http.Error(w, "禁止存取", http.StatusForbidden)
			return
		}
		run, err := a.st.StartRun(time.Time{})
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errUpdating) {
				status = http.StatusConflict
			}
			http.Error(w, err.Error(), status)
			return
		}
		go a.performUpdate(run)
		w.WriteHeader(http.StatusAccepted)
	})

	mux.HandleFunc("GET /api/csv/{kind}", func(w http.ResponseWriter, r *http.Request) {
		v := a.view.Load()
		if v == nil {
			http.Error(w, "還沒有資料", http.StatusNotFound)
			return
		}
		f := csvFiles[0] // 不認得的種類就給總表
		for _, c := range csvFiles {
			if c.kind == r.PathValue("kind") {
				f = c
			}
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+csvName(f.prefix, v)+`"`)
		if err := f.write(w, v); err != nil {
			log.Printf("輸出 CSV 失敗：%v", err)
		}
	})
	return a.checkHost(mux)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("輸出 JSON 失敗：%v", err)
	}
}
