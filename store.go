//go:build !js

package main

// store.go — SQLite 資料庫：每日快照、除權除息結果、預告表、ETF 配息組成、抓取進度、執行紀錄，
// 以及跨程序的更新鎖與補抓排程（StartRun、nextUpdate）。

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const schema = `
CREATE TABLE IF NOT EXISTS snapshot (       -- 每天每檔一列：收盤價、殖利率…
	date   TEXT NOT NULL,
	code   TEXT NOT NULL,
	market TEXT NOT NULL,
	kind   TEXT NOT NULL,
	name   TEXT NOT NULL,
	close  REAL,
	yield  REAL,
	div    TEXT,
	basis  TEXT,
	times  TEXT,
	pe     TEXT,
	pb     TEXT,
	PRIMARY KEY (date, code)
);
CREATE INDEX IF NOT EXISTS snapshot_code ON snapshot(code, date);
CREATE INDEX IF NOT EXISTS snapshot_market ON snapshot(market, date);

CREATE TABLE IF NOT EXISTS result (         -- 除權除息計算結果表（已除息）
	code      TEXT NOT NULL,
	ex_date   TEXT NOT NULL,
	market    TEXT NOT NULL,
	cash      REAL NOT NULL,
	pre_close REAL,
	mixed     INTEGER NOT NULL DEFAULT 0,
	stock     REAL NOT NULL DEFAULT 0,        -- 每股配幾股（除權時換算，算含息報酬用）
	PRIMARY KEY (code, ex_date)
);
CREATE INDEX IF NOT EXISTS result_market ON result(market, ex_date);
CREATE INDEX IF NOT EXISTS result_mixed ON result(code, ex_date) WHERE mixed = 1; -- 權息拆現金的進度，/api/status 常查

CREATE TABLE IF NOT EXISTS announce (       -- 除權除息預告表（現金股利與配股分開）
	code        TEXT NOT NULL,
	ex_date     TEXT NOT NULL,
	market      TEXT NOT NULL,
	name        TEXT NOT NULL,
	kind        TEXT NOT NULL,
	cash        REAL NOT NULL,
	stock_ratio REAL NOT NULL DEFAULT 0,
	PRIMARY KEY (code, ex_date)
);

CREATE TABLE IF NOT EXISTS div_detail (     -- 上市「權息」的明細（現金股利與配股分開），在背景慢慢補抓
	code       TEXT NOT NULL,
	ex_date    TEXT NOT NULL,
	cash       REAL,                          -- 每股現金股利（元）；NULL 表示還沒抓到
	stock      REAL,                          -- 每千股無償配股（股）
	tries      INTEGER NOT NULL DEFAULT 0,
	err        TEXT,
	fetched_at TEXT,
	PRIMARY KEY (code, ex_date)
);

CREATE TABLE IF NOT EXISTS etf_dist (       -- ETF 每次收益分配的來源組成（集保基金資訊觀測站），百分比
	code         TEXT NOT NULL,
	ex_date      TEXT NOT NULL,
	pay_date     TEXT,
	amount       REAL NOT NULL,
	dividend     REAL,                        -- 股利所得；組成都是 NULL 表示沒有揭露
	interest     REAL,                        -- 利息所得
	equalization REAL,                        -- 收益平準金
	capital      REAL,                        -- 已實現資本利得
	other        REAL,                        -- 其他所得
	overseas     INTEGER NOT NULL DEFAULT 0,  -- 可分配收益只有投資中華民國境外的所得（不扣二代健保）
	fetched_at   TEXT NOT NULL,
	PRIMARY KEY (code, ex_date)
);

CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS coverage (       -- 每個市場每一年的計算結果表抓到哪一天
	market     TEXT NOT NULL,
	year       INTEGER NOT NULL,
	through    TEXT NOT NULL,
	fetched_at TEXT NOT NULL,
	PRIMARY KEY (market, year)
);

CREATE TABLE IF NOT EXISTS run (            -- 每次更新的紀錄
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	started   TEXT NOT NULL,
	finished  TEXT,
	data_date TEXT,
	status    TEXT NOT NULL,                  -- running / ok / partial / failed
	message   TEXT NOT NULL DEFAULT ''
);
`

type Store struct {
	db         *sql.DB
	path       string
	memoryLock sync.Mutex
}

func openStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // 單機小資料庫，一條連線最單純，也不會互相鎖住
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("建立資料表失敗：%w", err)
	}
	s := &Store{db: db, path: path}
	// 舊版資料庫的 result 沒有 stock 欄：補上，並讓歷年資料重新抓（除權的配股才會補進來）。
	if err := s.tx(func(t *sql.Tx) error {
		var has int
		if err := t.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('result') WHERE name = 'stock'`).Scan(&has); err != nil {
			return err
		}
		if has != 0 {
			return nil
		}
		if _, err := t.Exec(`ALTER TABLE result ADD COLUMN stock REAL NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		// 舊資料沒有配股欄位：清掉涵蓋紀錄，下次更新時重新抓歷年資料
		_, err := t.Exec(`DELETE FROM coverage`)
		return err
	}); err != nil {
		db.Close()
		return nil, fmt.Errorf("更新資料表失敗：%w", err)
	}
	return s, nil
}

// Meta 讀一個設定值，沒有時回傳空字串。
func (s *Store) Meta(key string) string {
	var v string
	s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	return v
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES (?, ?)`, key, value)
	return err
}

func (s *Store) Close() error { return s.db.Close() }

// tx 在一個交易裡執行 fn，出錯就整個復原。
func (s *Store) tx(fn func(*sql.Tx) error) error {
	t, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(t); err != nil {
		t.Rollback()
		return err
	}
	return t.Commit()
}

func nullable(f float64, ok bool) any {
	if !ok {
		return nil
	}
	return f
}

// ---------- 快照 ----------

func (s *Store) SaveSnapshot(date string, rows []Row) error {
	return s.tx(func(t *sql.Tx) error {
		st, err := t.Prepare(`INSERT OR REPLACE INTO snapshot
			(date, code, market, kind, name, close, yield, div, basis, times, pe, pb)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, r := range rows {
			if _, err := st.Exec(date, r.Code, r.Market, r.Kind, r.Name, nullable(r.Close, r.HasClose),
				nullable(r.Yield, r.HasYield), r.Div, r.Basis, r.Times, r.PE, r.PB); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) latestSnapshotDate(market string) (string, error) {
	var d sql.NullString
	err := s.db.QueryRow(`SELECT MAX(date) FROM snapshot WHERE market = ?`, market).Scan(&d)
	return d.String, err
}

// LatestSnapshot 回傳每個市場最新一天的快照，以及各市場的資料日期（兩個市場不一定同一天更新）。
func (s *Store) LatestSnapshot() ([]Row, map[string]string, error) {
	dates := map[string]string{}
	var out []Row
	for _, m := range markets {
		d, err := s.latestSnapshotDate(m.label)
		if err != nil {
			return nil, nil, err
		}
		if d == "" {
			continue
		}
		dates[m.label] = d
		rows, err := s.snapshotRows(d, m.label)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, rows...)
	}
	return out, dates, nil
}

// SaveETFYields 把算好的 ETF 近 12 個月配息與殖利率寫回當天的快照，之後畫走勢圖用。
func (s *Store) SaveETFYields(v *View) error {
	return s.tx(func(t *sql.Tx) error {
		st, err := t.Prepare(`UPDATE snapshot SET yield = ?, div = ?, times = ?, basis = ? WHERE date = ? AND code = ?`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, r := range v.Rows {
			if r.Kind != "ETF" {
				continue
			}
			var y any
			if r.Yield != nil {
				y = *r.Yield
			}
			if _, err := st.Exec(y, r.Div, r.Times, r.Basis, r.Date, r.Code); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) snapshotRows(date, market string) ([]Row, error) {
	rs, err := s.db.Query(`SELECT code, market, kind, name, close, yield, div, basis, times, pe, pb
		FROM snapshot WHERE date = ? AND market = ? ORDER BY kind DESC, code`, date, market)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Row
	for rs.Next() {
		var r Row
		var c, y sql.NullFloat64
		if err := rs.Scan(&r.Code, &r.Market, &r.Kind, &r.Name, &c, &y, &r.Div, &r.Basis, &r.Times, &r.PE, &r.PB); err != nil {
			return nil, err
		}
		r.Close, r.HasClose = c.Float64, c.Valid
		r.Yield, r.HasYield = y.Float64, y.Valid
		out = append(out, r)
	}
	return out, rs.Err()
}

// Point 是走勢圖上的一天。
type Point struct {
	Date  string   `json:"date"`
	Close *float64 `json:"close"`
	Yield *float64 `json:"yield"`
}

func (s *Store) Trend(code string) ([]Point, error) {
	rs, err := s.db.Query(`SELECT date, close, yield FROM snapshot WHERE code = ? ORDER BY date`, code)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Point
	for rs.Next() {
		var p Point
		var c, y sql.NullFloat64
		if err := rs.Scan(&p.Date, &c, &y); err != nil {
			return nil, err
		}
		if c.Valid {
			p.Close = &c.Float64
		}
		if y.Valid {
			p.Yield = &y.Float64
		}
		out = append(out, p)
	}
	return out, rs.Err()
}

// CloseBefore 是某檔證券在某天之前最後一個有收盤價的快照（用來補除息前收盤價）。
func (s *Store) CloseBefore(code, date string) (float64, bool) {
	var c sql.NullFloat64
	err := s.db.QueryRow(`SELECT close FROM snapshot WHERE code = ? AND date < ? AND close IS NOT NULL
		ORDER BY date DESC LIMIT 1`, code, date).Scan(&c)
	return c.Float64, err == nil && c.Valid
}

// ---------- 預告表 ----------

// SaveAnnounces 存一個市場最新的預告表。還沒到除息日、但已經從預告表消失的（取消或改期）會刪掉。
func (s *Store) SaveAnnounces(market, today string, list []Announce) error {
	return s.tx(func(t *sql.Tx) error {
		if _, err := t.Exec(`DELETE FROM announce WHERE market = ? AND ex_date > ?`, market, today); err != nil {
			return err
		}
		st, err := t.Prepare(`INSERT OR REPLACE INTO announce (code, ex_date, market, name, kind, cash, stock_ratio)
			VALUES (?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, a := range list {
			if _, err := st.Exec(a.Code, day(a.Date), a.Market, a.Name, a.Kind, a.Cash, a.StockRatio); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) Announces() ([]Announce, error) {
	rs, err := s.db.Query(`SELECT code, ex_date, market, name, kind, cash, stock_ratio FROM announce`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Announce
	for rs.Next() {
		var a Announce
		var d string
		if err := rs.Scan(&a.Code, &d, &a.Market, &a.Name, &a.Kind, &a.Cash, &a.StockRatio); err != nil {
			return nil, err
		}
		a.Date = mustDay(d)
		out = append(out, a)
	}
	return out, rs.Err()
}

// ---------- 除權除息計算結果表 ----------

// HasResults 回傳這段期間是不是已經存了計算結果。
func (s *Store) HasResults(market string, from, to time.Time) bool {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM result WHERE market = ? AND ex_date BETWEEN ? AND ?`, market, day(from), day(to)).Scan(&n)
	return n > 0
}

// SaveResults 用一整段期間的計算結果取代資料庫裡同一期間的舊資料，並記下這一年抓到哪一天。
func (s *Store) SaveResults(market string, year int, from, to time.Time, events []Event) error {
	return s.tx(func(t *sql.Tx) error {
		if _, err := t.Exec(`DELETE FROM result WHERE market = ? AND ex_date BETWEEN ? AND ?`,
			market, day(from), day(to)); err != nil {
			return err
		}
		st, err := t.Prepare(`INSERT OR REPLACE INTO result (code, ex_date, market, cash, pre_close, mixed, stock)
			VALUES (?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, e := range events {
			if _, err := st.Exec(e.Code, day(e.Date), e.Market, e.Cash, nullable(e.PreClose, e.PreClose > 0), e.Mixed, e.Stock); err != nil {
				return err
			}
		}
		_, err = t.Exec(`INSERT OR REPLACE INTO coverage (market, year, through, fetched_at) VALUES (?,?,?,?)`,
			market, year, day(to), stamp())
		return err
	})
}

func (s *Store) Results() ([]Event, error) {
	rs, err := s.db.Query(`SELECT code, ex_date, market, cash, pre_close, mixed, stock FROM result`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Event
	for rs.Next() {
		var e Event
		var d string
		var p sql.NullFloat64
		if err := rs.Scan(&e.Code, &d, &e.Market, &e.Cash, &p, &e.Mixed, &e.Stock); err != nil {
			return nil, err
		}
		e.Date, e.PreClose = mustDay(d), p.Float64
		out = append(out, e)
	}
	return out, rs.Err()
}

// ---------- 權息明細 ----------

// Pending 是一筆還沒拆出現金的上市「權息」。
type Pending struct {
	Code string
	Date time.Time
}

// maxDetailTries 是一筆「權息」明細連續抓幾次失敗就先放著；之後每 detailRetryDays 天再試一次
// （證交所暫時出錯時，不會永遠卡在「還在補抓」）。
const (
	maxDetailTries  = 3
	detailRetryDays = 7
)

// detailState 是每一筆上市「權息」拆現金的狀態：ok 表示已經拆好（明細抓到現金，或預告表已經有現金），tries 是失敗幾次。
// PendingDetails 和 DetailProgress 都從這裡算，兩邊的定義才會一致。
const detailState = `SELECT r.code AS code, r.ex_date AS ex_date,
		d.cash IS NOT NULL OR EXISTS (SELECT 1 FROM announce a WHERE a.code = r.code AND a.ex_date = r.ex_date) AS ok,
		COALESCE(d.tries, 0) AS tries, COALESCE(d.fetched_at, '') AS fetched_at
	FROM result r LEFT JOIN div_detail d ON d.code = r.code AND d.ex_date = r.ex_date
	WHERE r.mixed = 1`

// PendingDetails 回傳還沒拆出現金的「權息」，新的先抓；失敗 maxDetailTries 次的先放著，每 detailRetryDays 天再試一次。預告表已經有現金的不用抓。
func (s *Store) PendingDetails(limit int) ([]Pending, error) {
	rs, err := s.db.Query(`SELECT code, ex_date FROM (`+detailState+`)
		WHERE NOT ok AND (tries < ? OR fetched_at < ?) ORDER BY ex_date DESC, code LIMIT ?`,
		maxDetailTries, stampAt(time.Now().In(taipei).AddDate(0, 0, -detailRetryDays)), limit)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Pending
	for rs.Next() {
		var p Pending
		var d string
		if err := rs.Scan(&p.Code, &d); err != nil {
			return nil, err
		}
		p.Date = mustDay(d)
		out = append(out, p)
	}
	return out, rs.Err()
}

// SaveDetail 記下一筆明細；fetchErr 不是 nil 時只記錯誤、累計次數。
func (s *Store) SaveDetail(p Pending, cash, stock float64, fetchErr error) error {
	now := stamp()
	if fetchErr != nil {
		_, err := s.db.Exec(`INSERT INTO div_detail (code, ex_date, tries, err, fetched_at) VALUES (?,?,1,?,?)
			ON CONFLICT (code, ex_date) DO UPDATE SET tries = tries + 1, err = excluded.err, fetched_at = excluded.fetched_at`,
			p.Code, day(p.Date), fetchErr.Error(), now)
		return err
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO div_detail (code, ex_date, cash, stock, tries, err, fetched_at)
		VALUES (?,?,?,?,0,NULL,?)`, p.Code, day(p.Date), cash, stock, now)
	return err
}

// Detail 是一次「權息」拆開後的金額。
type Detail struct {
	Cash  float64 // 每股現金股利（元）
	Stock float64 // 每股配幾股（每千股配 10 股 = 0.01）
}

// Details 回傳已經抓到的明細：代號 → 除息日 → 明細。
func (s *Store) Details() (map[string]map[string]Detail, error) {
	rs, err := s.db.Query(`SELECT code, ex_date, cash, COALESCE(stock, 0) FROM div_detail WHERE cash IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]map[string]Detail{}
	for rs.Next() {
		var c, d string
		var x Detail
		if err := rs.Scan(&c, &d, &x.Cash, &x.Stock); err != nil {
			return nil, err
		}
		x.Stock /= 1000
		if out[c] == nil {
			out[c] = map[string]Detail{}
		}
		out[c][d] = x
	}
	return out, rs.Err()
}

// DetailProgress 回傳上市「權息」拆現金的進度：已拆好、暫時放著（試了 maxDetailTries 次都失敗）、全部的筆數。
func (s *Store) DetailProgress() (done, failed, total int, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*), COUNT(CASE WHEN ok THEN 1 END), COUNT(CASE WHEN NOT ok AND tries >= ? THEN 1 END)
		FROM (`+detailState+`)`, maxDetailTries).Scan(&total, &done, &failed)
	return
}

// ---------- ETF 配息組成 ----------

// SaveDists 存 ETF 配息組成；同一檔同一天的會覆蓋（預估值之後可能更新）。
func (s *Store) SaveDists(list []ETFDist) error {
	now := stamp()
	return s.tx(func(t *sql.Tx) error {
		st, err := t.Prepare(`INSERT OR REPLACE INTO etf_dist
			(code, ex_date, pay_date, amount, dividend, interest, equalization, capital, other, overseas, fetched_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer st.Close()
		for _, d := range list {
			m, ok := DistMix{}, d.Mix != nil
			if ok {
				m = *d.Mix
			}
			if _, err := st.Exec(d.Code, d.Date, d.Pay, d.Amount, nullable(m.Dividend, ok), nullable(m.Interest, ok),
				nullable(m.Equalization, ok), nullable(m.Capital, ok), nullable(m.Other, ok), d.Overseas, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// Dists 回傳全部 ETF 配息組成：代號 → 由舊到新。
func (s *Store) Dists() (map[string][]ETFDist, error) {
	rs, err := s.db.Query(`SELECT code, ex_date, COALESCE(pay_date, ''), amount, dividend, interest, equalization, capital, other, overseas
		FROM etf_dist ORDER BY code, ex_date`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string][]ETFDist{}
	for rs.Next() {
		var d ETFDist
		var v [5]sql.NullFloat64
		if err := rs.Scan(&d.Code, &d.Date, &d.Pay, &d.Amount, &v[0], &v[1], &v[2], &v[3], &v[4], &d.Overseas); err != nil {
			return nil, err
		}
		if v[0].Valid {
			d.Mix = &DistMix{v[0].Float64, v[1].Float64, v[2].Float64, v[3].Float64, v[4].Float64}
		}
		out[d.Code] = append(out[d.Code], d)
	}
	return out, rs.Err()
}

// Coverage 回傳每個市場每一年的計算結果表抓到哪一天。
func (s *Store) Coverage() (map[string]map[int]time.Time, error) {
	rs, err := s.db.Query(`SELECT market, year, through FROM coverage`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]map[int]time.Time{}
	for rs.Next() {
		var m, through string
		var y int
		if err := rs.Scan(&m, &y, &through); err != nil {
			return nil, err
		}
		if out[m] == nil {
			out[m] = map[int]time.Time{}
		}
		out[m][y] = mustDay(through)
	}
	return out, rs.Err()
}

// ---------- 執行紀錄 ----------

type Run struct {
	ID       int64  `json:"id"`
	Started  string `json:"started"`
	Finished string `json:"finished"`
	DataDate string `json:"dataDate"`
	Status   string `json:"status"`
	Message  string `json:"message"`
}

var errUpdating = errors.New("已經在更新了")

type activeRun struct {
	id      int64
	release func()
}

// 鎖檔的寫入交易由作業系統在程序結束時釋放。等待網路期間主資料庫仍可讀寫。
func (s *Store) lockUpdates() (func(), error) {
	if s.path == ":memory:" {
		if !s.memoryLock.TryLock() {
			return nil, errUpdating
		}
		return s.memoryLock.Unlock, nil
	}
	db, err := sql.Open("sqlite", s.path+".update.lock?_txlock=immediate")
	if err != nil {
		return nil, err
	}
	lock, err := db.Begin()
	if err != nil {
		db.Close()
		var e *sqlite.Error
		if errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_BUSY {
			return nil, errUpdating
		}
		return nil, err
	}
	return func() {
		lock.Rollback()
		db.Close()
	}, nil
}

// StartRun 取得跨程序鎖後再檢查排程。零值代表手動更新，回傳 nil 表示尚未到期。
func (s *Store) StartRun(slot time.Time) (*activeRun, error) {
	release, err := s.lockUpdates()
	if err != nil {
		return nil, err
	}
	// 取得鎖後才能判定舊紀錄已中斷。即使本期重試用盡，也要解除網頁的更新中狀態。
	if _, err := s.db.Exec(`UPDATE run SET status = 'failed', message = '程式在更新途中被關閉' WHERE status = 'running'`); err != nil {
		release()
		return nil, err
	}
	if !slot.IsZero() {
		next, err := s.nextUpdate(slot)
		if err != nil || next.After(time.Now()) {
			release()
			return nil, err
		}
	}
	var id int64
	if err := s.db.QueryRow(`INSERT INTO run (started, status) VALUES (?, 'running') RETURNING id`, stamp()).Scan(&id); err != nil {
		release()
		return nil, err
	}
	return &activeRun{id: id, release: release}, nil
}

func (s *Store) FinishRun(id int64, dataDate, status, message string) error {
	_, err := s.db.Exec(`UPDATE run SET finished = ?, data_date = ?, status = ?, message = ? WHERE id = ?`,
		stamp(), dataDate, status, message, id)
	return err
}

// LastRun 回傳最近一次執行紀錄；onlySucceeded 為 true 時只看成功或部分成功的。
func (s *Store) LastRun(onlySucceeded bool) (*Run, error) {
	q := `SELECT id, started, COALESCE(finished,''), COALESCE(data_date,''), status, message FROM run`
	if onlySucceeded {
		q += ` WHERE status IN ('ok','partial')`
	}
	q += ` ORDER BY id DESC LIMIT 1`
	var r Run
	err := s.db.QueryRow(q).Scan(&r.ID, &r.Started, &r.Finished, &r.DataDate, &r.Status, &r.Message)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// nextUpdate 依本期紀錄決定補抓時間，重開程式或從工作排程器更新也共用同一個上限。
func (s *Store) nextUpdate(slot time.Time) (time.Time, error) {
	var status, finished string
	var attempts int
	err := s.db.QueryRow(`SELECT status, COALESCE(finished, started), COUNT(*) OVER ()
		FROM run WHERE started >= ? ORDER BY id DESC LIMIT 1`, stampAt(slot)).Scan(&status, &finished, &attempts)
	if err == sql.ErrNoRows {
		return slot, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	if status == "running" {
		return slot, nil // StartRun 取得鎖才會接手中斷的更新
	}
	const maxRetries = 12
	if status == "ok" || attempts > maxRetries {
		return slot.AddDate(0, 0, 1), nil
	}
	last, err := time.Parse(time.RFC3339, finished)
	if err != nil {
		return time.Time{}, err
	}
	return last.Add(30 * time.Minute), nil
}
