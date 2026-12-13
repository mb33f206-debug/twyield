package main

// 靜態網站只帶試算所需的公開行情。逐欄挑選資料，避免把先前的試算條件或快取帶出去。

import (
	"encoding/json"
	"errors"
	"io"
	"time"
)

const plannerDataVersion = 1

type plannerData struct {
	Version   int                          `json:"version"`
	DataDate  string                       `json:"dataDate"`
	Dates     map[string]string            `json:"dates"`
	PaidYears int                          `json:"paidYears"`
	Coverage  map[string]map[int]time.Time `json:"coverage"`
	Rows      []plannerRow                 `json:"rows"`
}

type plannerRow struct {
	Code    string        `json:"code"`
	Name    string        `json:"name"`
	Kind    string        `json:"kind"`
	Market  string        `json:"market"`
	Close   *float64      `json:"close"`
	Next    *Next         `json:"next,omitempty"`
	Markets []string      `json:"markets"`
	Divs    []plannerDiv  `json:"divs,omitempty"`
	Dists   []plannerDist `json:"dists,omitempty"`
}

type plannerDiv struct {
	Date     string  `json:"date"`
	Cash     float64 `json:"cash"`
	PreClose float64 `json:"preClose"`
	Mixed    bool    `json:"mixed,omitempty"`
	Stock    float64 `json:"stock,omitempty"`
}

type plannerDist struct {
	Date     string   `json:"date"`
	Pay      string   `json:"pay,omitempty"` // 發放日：每個月都要入帳時用來決定入帳月份
	Mix      *DistMix `json:"mix,omitempty"`
	Overseas bool     `json:"overseas,omitempty"`
}

func writePlannerData(w io.Writer, v *View) error {
	if v == nil || len(v.Rows) == 0 {
		return errors.New("還沒有可供試算的資料")
	}
	data := plannerData{Version: plannerDataVersion, DataDate: v.DataDate, Dates: v.Dates,
		PaidYears: v.PaidYears, Coverage: v.cov, Rows: make([]plannerRow, len(v.Rows))}
	for i, r := range v.Rows {
		row := plannerRow{Code: r.Code, Name: r.Name, Kind: r.Kind, Market: r.Market, Close: r.Close,
			Next: r.Next, Markets: r.mkts, Divs: make([]plannerDiv, len(r.divs)), Dists: make([]plannerDist, len(r.dists))}
		for j, d := range r.divs {
			row.Divs[j] = plannerDiv{Date: d.Date, Cash: d.Cash, PreClose: d.PreClose, Mixed: d.Mixed, Stock: d.Stock}
		}
		for j, d := range r.dists {
			row.Dists[j] = plannerDist{Date: d.Date, Pay: d.Pay, Mix: d.Mix, Overseas: d.Overseas}
		}
		data.Rows[i] = row
	}
	return json.NewEncoder(w).Encode(data)
}

// readPlannerData 重建試算用的 View。各市場的收盤日可能不同，年度統計要和 buildView 一樣按該列的收盤日截止。
func readPlannerData(r io.Reader) (*View, error) {
	var data plannerData
	if err := json.NewDecoder(r).Decode(&data); err != nil {
		return nil, errors.New("無法讀取存股規劃資料，請重新整理網頁")
	}
	if data.Version != plannerDataVersion {
		return nil, errors.New("存股規劃資料版本不符，請重新整理網頁")
	}
	v := &View{DataDate: data.DataDate, end: mustDay(data.DataDate), Dates: data.Dates,
		PaidYears: data.PaidYears, cov: data.Coverage, dataYear: map[string]int{}, Rows: make([]ViewRow, len(data.Rows))}
	if v.end.IsZero() || v.PaidYears < 1 || len(v.Rows) == 0 {
		return nil, errors.New("存股規劃資料不完整")
	}
	ends := make(map[string]time.Time, len(v.Dates))
	for market, date := range v.Dates {
		ends[market] = mustDay(date)
		v.dataYear[market] = ends[market].Year()
	}
	for i, row := range data.Rows {
		end := ends[row.Market]
		if end.IsZero() || row.Code == "" || len(row.Markets) == 0 {
			return nil, errors.New("存股規劃缺少標的或市場資料")
		}
		vr := ViewRow{Code: row.Code, Name: row.Name, Kind: row.Kind, Market: row.Market, Close: row.Close,
			Date: v.Dates[row.Market], Next: row.Next, mkts: row.Markets, byYear: map[int]*YearStat{},
			divs: make([]Div, len(row.Divs)), dists: make([]ETFDist, len(row.Dists))}
		for j, d := range row.Divs {
			date := mustDay(d.Date)
			if date.IsZero() {
				return nil, errors.New("存股規劃的除權息日期不正確")
			}
			vr.divs[j] = Div{Date: d.Date, date: date, Cash: d.Cash, PreClose: d.PreClose, Mixed: d.Mixed, Stock: d.Stock}
			if !date.After(end) && d.Cash > 0 {
				addYearDiv(vr.byYear, vr.divs[j])
			}
		}
		for j, d := range row.Dists {
			vr.dists[j] = ETFDist{Date: d.Date, Pay: d.Pay, Mix: d.Mix, Overseas: d.Overseas}
		}
		v.Rows[i] = vr
	}
	return v, nil
}
