package main

// 瀏覽器在 Web Worker 裡初始化一次，後續試算共用同一份 View 與篩選快取。

import (
	"bytes"
	"encoding/json"
	"net/url"
	"syscall/js"
)

var plannerView *View

func main() {
	js.Global().Set("twyieldInit", js.FuncOf(initPlanner))
	js.Global().Set("twyieldPlan", js.FuncOf(runPlanner))
	select {}
}

func initPlanner(_ js.Value, args []js.Value) any {
	plannerView = nil
	if len(args) != 1 || !args[0].InstanceOf(js.Global().Get("Uint8Array")) {
		return "請提供存股規劃資料"
	}
	buf := make([]byte, args[0].Length())
	js.CopyBytesToGo(buf, args[0])
	v, err := readPlannerData(bytes.NewReader(buf))
	if err != nil {
		return err.Error()
	}
	plannerView = v
	return ""
}

func runPlanner(_ js.Value, args []js.Value) any {
	if plannerView == nil {
		return `{"error":"尚未載入存股規劃資料"}`
	}
	if len(args) != 1 || args[0].Type() != js.TypeString {
		return `{"error":"請提供存股規劃條件"}`
	}
	q, err := url.ParseQuery(args[0].String())
	if err != nil {
		return `{"error":"無法解析存股規劃條件"}`
	}
	o, err := planOpts(q, plannerView.PaidYears)
	if err != nil {
		b, _ := json.Marshal(map[string]string{"error": err.Error()})
		return string(b)
	}
	b, err := json.Marshal(buildPlan(plannerView, o))
	if err != nil {
		return `{"error":"無法輸出存股規劃結果"}`
	}
	return string(b)
}
