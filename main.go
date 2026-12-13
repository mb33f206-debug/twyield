//go:build !js

// twyield — 台股上市、上櫃「股票 + ETF」殖利率與歷年配息：每天自動抓一次存進資料庫，用瀏覽器查看。
//
// 用法：
//
//	twyield                 啟動網頁（http://127.0.0.1:8787），每天 18:30 自動更新；直接點兩下執行檔就是這個
//	twyield serve -at 19:00 -addr 127.0.0.1:8787 -open=false
//	twyield update          立即更新一次就結束（給 Windows 工作排程器用）
//	twyield csv -o 資料夾   把最新資料輸出成兩個 CSV
//	twyield pages -o bin/pages  匯出靜態網頁與行情資料，試算引擎另由 scripts/build-pages.mjs 編譯
//	twyield plan -monthly 30000 -every -need 5 -kind ETF -k 5 -nhi avoid
//	twyield plan -monthly 30000 -need 1  只看近 12 個月已除息的現金股利，包含特別股利
//	twyield plan -monthly 30000 -required 2330:100,0056:1000
//	                        存股規劃：依月領目標估算本金與股數（網頁上的「存股規劃」也是這個）
//
// 共通參數：-db 資料庫檔案（預設在執行檔旁邊的 twyield.db）、-years 歷年配息抓幾年（預設 10）、
// -twse 每次更新最多對 www.twse.com.tw 送幾個請求（預設 4，它的防爬蟲很敏感）。
//
// 資料來源全部是證交所與櫃買中心的官方免費公開資料，說明見 calc.go 與 fetch.go。
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func main() {
	cmd, args := "serve", os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	exe, _ := os.Executable()
	exeDir := filepath.Dir(exe)

	fs := flag.NewFlagSet("twyield "+cmd, flag.ExitOnError)
	dbPath := fs.String("db", filepath.Join(exeDir, "twyield.db"), "資料庫檔案")
	years := fs.Int("years", 10, "歷年配息抓幾年（1–20）")
	budget := fs.Int("twse", 4, "每次更新最多對 www.twse.com.tw 送幾個請求")
	var addr, at, out, kind, nhi, required, seed *string
	var open, every, keepLoss, keepUneven, countEq *bool
	var monthly *float64
	var need, spread, details *int
	switch cmd {
	case "serve":
		addr = fs.String("addr", "127.0.0.1:8787", "網頁伺服器位址")
		at = fs.String("at", "18:30", "每天幾點自動更新（台灣時間）")
		open = fs.Bool("open", true, "啟動後自動打開瀏覽器")
	case "update":
		details = fs.Int("details", 0, "更新後最多補抓幾筆權息明細（預設不補抓）")
	case "csv":
		out = fs.String("o", ".", "CSV 輸出資料夾")
	case "pages":
		out = fs.String("o", "bin/pages", "靜態網站輸出資料夾（需為空目錄）")
		seed = fs.String("seed", "", "另外儲存公開行情供下次更新使用（不可放在網站目錄內）")
	case "seed":
		seed = fs.String("from", "", "公開行情壓縮檔，僅可匯入新資料庫")
	case "plan":
		monthly = fs.Float64("monthly", 30000, "每個月想領多少（元）")
		every = fs.Bool("every", false, "每個月都要入帳（預設是全年平均每月）")
		need = fs.Int("need", 5, "配息紀錄（1 看近 12 個月，3、5、10 看連續配息的完整年度）")
		kind = fs.String("kind", "", "只看 ETF 或 股票（預設全部）")
		spread = fs.Int("k", 5, "至少分散幾檔")
		required = fs.String("required", "", "必選代號與最低股數，例如 2330:100,0056:1000，省略股數代表至少 1 股")
		keepLoss = fs.Bool("keeploss", false, "含息報酬是負的（賺股息、賠價差）也列入")
		keepUneven = fs.Bool("keepuneven", false, "配息忽高忽低的也列入")
		countEq = fs.Bool("counteq", false, "ETF 配息裡的收益平準金也算收入（預設扣掉）")
		nhi = fs.String("nhi", "deduct", "二代健保補充保費：deduct 扣掉、avoid 每一筆都壓在 2 萬元以下")
	default:
		fmt.Fprintln(os.Stderr, "用法：twyield [serve|update|csv|plan|pages|seed] [參數]，加上 -h 看各指令的參數")
		os.Exit(2)
	}
	fs.Parse(args)
	if *years < 1 || *years > 20 {
		fmt.Fprintln(os.Stderr, "-years 要介於 1 到 20")
		os.Exit(2)
	}
	if *budget < 0 { // 負數會變成不限次數，一次送出所有缺的年度，容易被證交所封鎖
		fmt.Fprintln(os.Stderr, "-twse 不能是負數")
		os.Exit(2)
	}
	if cmd != "plan" && fs.NArg() > 0 { // 只有 plan 會讀後面的代號（要排除的標的）
		fmt.Fprintf(os.Stderr, "看不懂的參數 %q：指令要寫在最前面，例如 twyield update -db 資料庫\n", fs.Arg(0))
		os.Exit(2)
	}

	log.SetFlags(0)
	if cmd == "seed" {
		if *seed == "" {
			log.Fatalln("請用 -from 指定公開行情檔案")
		}
		if err := restoreMarketSeed(*seed, *dbPath); err != nil {
			log.Fatalln("無法建立行情資料庫：", err)
		}
		return
	}
	if cmd == "pages" {
		if err := exportSnapshot(*dbPath, *years, *out, *seed); err != nil {
			log.Fatalln("靜態網站匯出失敗：", err)
		}
		return
	}
	if cmd == "serve" {
		// 伺服器模式同時寫一份紀錄檔，視窗關掉後還查得到。
		if f, err := os.OpenFile(filepath.Join(filepath.Dir(*dbPath), "twyield.log"),
			os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			log.SetOutput(io.MultiWriter(os.Stderr, f))
		}
		log.SetFlags(log.LstdFlags)
	}

	st, err := openStore(*dbPath)
	if err != nil {
		log.Fatalln("無法開啟資料庫：", err)
	}
	defer st.Close()
	opts := UpdateOpts{Years: *years, TwseBudget: *budget}

	mustView := func() *View {
		v, err := buildView(st, *years)
		if err != nil || v == nil {
			log.Fatalln("資料庫裡還沒有資料，請先執行 twyield update：", err)
		}
		return v
	}

	switch cmd {
	case "update":
		run, err := st.StartRun(time.Time{})
		if err != nil {
			log.Fatalln("無法開始更新：", err)
		}
		app := &App{st: st, opts: opts}
		res := app.performUpdate(run)
		for _, n := range res.Notes {
			fmt.Println("  ⚠", n)
		}
		if res.Status == "failed" {
			os.Exit(1)
		}
		if *details > 0 {
			app.fillDetailBatch(*details)
		}

	case "csv":
		v := mustView()
		for _, c := range csvFiles {
			p := filepath.Join(*out, csvName(c.prefix, v))
			f, err := os.Create(p)
			if err == nil {
				err = c.write(f, v)
				f.Close()
			}
			if err != nil {
				log.Fatalln("寫入 CSV 失敗：", err)
			}
			fmt.Println("已寫入", p)
		}

	case "plan":
		v := mustView()
		q := url.Values{"monthly": {fmt.Sprint(*monthly)}, "years": {fmt.Sprint(*need)}, "kind": {*kind},
			"k": {fmt.Sprint(*spread)}, "nhi": {*nhi}, "exclude": {strings.Join(fs.Args(), ",")}, "required": {*required},
			"countEq": {fmt.Sprint(*countEq)}, "keepLoss": {fmt.Sprint(*keepLoss)}, "keepUneven": {fmt.Sprint(*keepUneven)}}
		if *every {
			q.Set("mode", "every")
		}
		o, err := planOpts(q, v.PaidYears)
		if err != nil {
			log.Fatalln(err)
		}
		printPlan(buildPlan(v, o))

	case "serve":
		hm, err := time.Parse("15:04", *at)
		if err != nil {
			log.Fatalln("-at 的格式要像 18:30：", err)
		}
		url := "http://" + *addr + "/"
		ln, err := net.Listen("tcp", *addr)
		if err != nil {
			// 多半是已經開著一個了：直接打開那一個。
			log.Printf("無法使用 %s（%v），可能已經在執行，直接打開瀏覽器", *addr, err)
			if *open {
				openBrowser(url)
			}
			return
		}
		app := &App{st: st, opts: opts, at: *at, addr: *addr}
		app.refreshView()
		go app.backfillDetails()
		go app.schedule(time.Duration(hm.Hour())*time.Hour + time.Duration(hm.Minute())*time.Minute)
		log.Printf("網頁：%s（每天 %s 自動更新；關掉這個視窗就會停止）", url, *at)
		if *open {
			openBrowser(url)
		}
		srv := &http.Server{Handler: app.routes(), ReadHeaderTimeout: 10 * time.Second}
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalln(err)
		}
	}
}

func openBrowser(url string) {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		c = exec.Command("open", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	if err := c.Start(); err != nil {
		log.Printf("無法自動打開瀏覽器，請手動開啟 %s", url)
	}
}

func printPlan(p *Plan) {
	mode := "全年平均每月"
	if p.EveryMonth {
		mode = "每個月都要入帳"
	}
	nhi := "扣掉補充保費"
	if p.NHI == nhiAvoid {
		nhi = "每筆都壓在 2 萬以下"
	}
	period := fmt.Sprintf("%d–%d 年每年都有配現金", p.FromYear, p.ToYear)
	yieldLabel := "保守"
	columns := fmt.Sprintf("%7s %7s %7s %8s", yieldLabel, "近一年", "中位數", "含息報酬")
	if p.Years == 1 {
		period = "近 12 個月已除息的現金股利（含一次性高額配息）"
		yieldLabel = "近一年試算"
		columns = fmt.Sprintf("%7s %7s", "試算", "原始")
	}
	fmt.Printf("資料日期 %s｜每月 %.0f 元（%s）｜%s｜至少分散 %d 檔｜%s\n",
		p.DataDate, p.Monthly, mode, period, p.Spread, nhi)
	fmt.Printf("共 %d 檔，符合條件 %d 檔，使用者排除 %d 檔\n", p.Total, len(p.Candidates), len(p.Excluded))
	for _, r := range p.Reasons {
		fmt.Printf("  不符合：%s %d 檔\n", r.Reason, r.N)
	}
	if p.Warn != "" {
		fmt.Println("⚠", p.Warn)
	}
	if len(p.Holdings) == 0 {
		return
	}
	fmt.Printf("\n%-7s %-12s %8s %8s %10s %6s %s %9s %8s %8s %8s %s\n",
		"代號", "名稱", "股價", "股數", "金額", "占比", columns, "年領", "補充保費", "單次最多", "計費", "入帳月")
	for _, h := range p.Holdings {
		yields := fmt.Sprintf("%6.2f%% %6.2f%%", h.Est, h.CurYield)
		if p.Years != 1 {
			tr := "—"
			if h.TotalRet != nil {
				tr = fmt.Sprintf("%.0f%%", *h.TotalRet)
			}
			yields += fmt.Sprintf(" %6.2f%% %8s", h.MedYield, tr)
		}
		weight := fmt.Sprintf("%.2f%%", h.Weight)
		if h.Weight < 0.01 {
			weight = "<0.01%"
		}
		if shares := p.Required[h.Code]; shares > 0 {
			h.Note = joinNote(h.Note, fmt.Sprintf("必選，至少 %d 股", shares))
		}
		fmt.Printf("%-7s %-12s %8.2f %8d %10.0f %6s %s %9.0f %8.0f %8.0f %8.0f %v %s\n", h.Code, h.Name, h.Price,
			h.Shares, h.Cost, weight, yields, h.Annual, h.Premium, h.MaxPay, h.MaxSubj, h.Months, h.Note)
	}
	fmt.Printf("\n本金 %.0f 元｜預估年領 %.0f 元，補充保費 %.0f 元，實領 %.0f 元（月均 %.0f）｜組合%s殖利率 %.2f%%\n",
		p.Capital, p.Annual, p.Premium, p.Net, p.Net/12, yieldLabel, p.Yield)
	if p.AutoCapital > 0 {
		fmt.Printf("未設必選時本金 %.0f 元｜指定必選後相差 %+.0f 元\n", p.AutoCapital, p.Capital-p.AutoCapital)
	}
	fmt.Print("每月預估入帳：")
	for m, x := range p.ByMonth {
		fmt.Printf("%d月 %.0f  ", m+1, x)
	}
	fmt.Println()
	for _, c := range p.Compare {
		fmt.Printf("  至少分散 %2d 檔：本金約 %.0f 元\n", c.Spread, c.Capital)
	}
}
