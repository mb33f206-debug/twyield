package main

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// candidatesShown 是 /api/plan 預設回傳的候選檔數（網頁一次顯示 30 檔，也是分散檔數的上限）。
const candidatesShown = 30

// planResponse 是網頁（/api/plan 和瀏覽器版）的試算結果：候選清單只留前 shown 檔（網頁按「再顯示」時加大），
// 全部的檔數在 Matched。候選動輒上千檔，每次改目標都整份編碼、解析，花的時間是試算本身的十幾倍。
func planResponse(v *View, q url.Values) (*Plan, error) {
	o, err := planOpts(q, v.PaidYears)
	if err != nil {
		return nil, err
	}
	p := buildPlan(v, o)
	p.Matched = len(p.Candidates)
	shown := candidatesShown
	if n, err := strconv.Atoi(q.Get("shown")); err == nil && n > shown {
		shown = n
	}
	p.Candidates = p.Candidates[:min(shown, len(p.Candidates))]
	return p, nil
}

// planOpts 解析存股規劃的查詢參數：monthly、mode（avg / every）、years（1 / 3 / 5 / 10）、kind、k、
// nhi（deduct / avoid）、countEq、keepLoss、keepUneven（1 或 true 表示勾選）、exclude、required（例如 2330:100,0056）。
// maxYears 是資料庫抓了幾年的歷史（-years），連續配息年數不能超過它。
func planOpts(q url.Values, maxYears int) (PlanOpts, error) {
	o := PlanOpts{Years: 5, Spread: 5, NHI: nhiDeduct, Exclude: map[string]bool{}}
	m, err := strconv.ParseFloat(q.Get("monthly"), 64)
	if err != nil || !(m >= 1 && m <= 1e8) { // 這樣寫 NaN 也會擋掉
		return o, errors.New("每月金額要是 1 到 1 億之間的數字")
	}
	o.Monthly = m
	flag := func(k string) bool { b, _ := strconv.ParseBool(q.Get(k)); return b }
	o.EveryMonth = q.Get("mode") == "every"
	o.KeepLoss = flag("keepLoss")
	o.KeepUneven = flag("keepUneven")
	o.CountEq = flag("countEq")
	switch n := q.Get("nhi"); n {
	case "", nhiDeduct:
	case nhiAvoid:
		o.NHI = n
	default:
		return o, errors.New("補充保費只能選 deduct 或 avoid")
	}
	if y := q.Get("years"); y != "" {
		if o.Years, err = strconv.Atoi(y); err != nil || (o.Years != 1 && o.Years != 3 && o.Years != 5 && o.Years != 10) {
			return o, errors.New("配息年數只能是 1、3、5、10")
		}
	}
	if o.Years > maxYears {
		return o, fmt.Errorf("資料只抓了近 %d 年，看不了 %d 年；要看的話用 -years %d 重新啟動", maxYears, o.Years, o.Years)
	}
	switch k := q.Get("kind"); k {
	case "", "ETF", "股票":
		o.Kind = k
	default:
		return o, errors.New("類型只能是 ETF 或 股票")
	}
	if k := q.Get("k"); k != "" {
		if o.Spread, err = strconv.Atoi(k); err != nil || o.Spread < 1 || o.Spread > 30 {
			return o, errors.New("分散檔數要介於 1 到 30")
		}
	}
	for _, c := range strings.Split(q.Get("exclude"), ",") {
		if c = strings.TrimSpace(c); c != "" {
			o.Exclude[strings.ToUpper(c)] = true
		}
	}
	for _, list := range q["required"] {
		if strings.TrimSpace(list) == "" {
			continue
		}
		if o.Required == nil {
			o.Required = make(map[string]int)
		}
		for _, part := range strings.Split(list, ",") {
			code, quantity, specified := strings.Cut(part, ":")
			code = strings.ToUpper(strings.TrimSpace(code))
			if code == "" || strings.Trim(code, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
				return o, errors.New("必選股請填代號，指定最低股數時請用 2330:100 的格式")
			}
			shares := 1
			if specified {
				shares, err = strconv.Atoi(strings.TrimSpace(quantity))
				if err != nil || shares < 1 {
					return o, fmt.Errorf("%s 的最低股數須為正整數", code)
				}
			}
			if o.Exclude[code] {
				return o, fmt.Errorf("%s 不能同時設為必選和排除", code)
			}
			if o.Required[code] != 0 {
				return o, fmt.Errorf("必選股 %s 重複，請合併為一筆", code)
			}
			o.Required[code] = shares
		}
	}
	return o, nil
}
