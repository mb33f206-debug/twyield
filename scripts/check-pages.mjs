// 部署前離線檢查匯出的網站。用法：node scripts/check-pages.mjs bin/pages
import assert from "node:assert/strict";
import {readFileSync, readdirSync} from "node:fs";
import {join} from "node:path";
import vm from "node:vm";

const root = process.argv[2] ?? "bin/pages";

// 只允許本次檢查讀到的檔案，避免誤發資料庫、日誌、憑證或上次匯出的個股。
const files = new Set();
function collect(dir = "") {
  for (const entry of readdirSync(join(root, dir), {withFileTypes: true})) {
    const name = dir + entry.name;
    if (entry.isDirectory() && (name === "data" || name === "data/stocks")) {
      collect(name + "/");
    } else {
      assert(entry.isFile(), `網站不應包含此目錄或連結：${name}`);
      if (name !== ".nojekyll") files.add(name);
    }
  }
}
function read(name, encoding = "utf8") {
  assert(files.delete(name), `缺少網站檔案：${name}`);
  const content = readFileSync(join(root, name), encoding);
  assert(content.length, `網站檔案為空：${name}`);
  return content;
}

collect();
const html = read("index.html");
assert.match(html, /<script\b[^>]*\ssrc=["']\.\/pages\.js["']/, "首頁未載入 ./pages.js");
new vm.Script(html.match(/<script>([\s\S]*?)<\/script>/)[1], {filename: "index.html"});
assert.match(read("GO-LICENSE.txt"), /The Go Authors/);
for (const filename of ["pages.js", "planner-worker.js"]) {
  new vm.Script(read(filename), {filename});
}

const view = JSON.parse(read("data/view.json"));
const status = JSON.parse(read("data/status.json"));
assert(Array.isArray(view.rows) && view.rows.length, "總表沒有資料");
assert.match(view.dataDate, /^\d{4}-\d{2}-\d{2}$/);
assert(view.built > 0 && Array.isArray(view.coverage), "總表缺少更新時間或涵蓋年度");
assert.equal(status.dataDate, view.dataDate, "狀態與總表的資料日期不一致");
assert.equal(status.viewBuilt, view.built, "狀態與總表的版本不一致");
assert.deepEqual(status.coverage, view.coverage, "狀態與總表的涵蓋年度不一致");
assert(Number.isFinite(Date.parse(status.publishedAt)), "發布時間無效");
const publicFields = ["dataDate", "viewBuilt", "coverage", "publishedAt", "details"];
assert(Object.keys(status).every(key => publicFields.includes(key)), "網站狀態包含非公開欄位");
for (const kind of ["main", "history"]) {
  const csv = read(`data/${kind}.csv`).trim();
  assert(csv.startsWith("市場,類型,代號,名稱,收盤價,") && csv.split("\n").length >= view.rows.length + 1,
    `${kind}.csv 缺少欄名或資料列`);
}
for (const [prefix, rows] of Map.groupBy(view.rows, row => row.code.slice(0, 2))) {
  assert.match(prefix, /^[A-Z0-9]{2}$/);
  const stocks = JSON.parse(read(`data/stocks/${prefix}.json`));
  assert.equal(Object.keys(stocks).length, rows.length, `${prefix}.json 的代號數與總表不符`);
  for (const row of rows) {
    const stock = stocks[row.code];
    assert.deepEqual(stock?.row, row, `${row.code} 個股資料與總表不符`);
    assert([stock.years, stock.divs, stock.dists, stock.trend].every(Array.isArray) &&
      stock.years.length === view.paidYears && stock.paidYears === view.paidYears,
      `${row.code} 缺少歷史資料`);
    assert.deepEqual(stock.wins, view.wins, `${row.code} 平均配息年數有誤`);
  }
}

const runtime = read("wasm_exec.js");
const wasm = read("planner.wasm", null);
const data = read("data/planner.bin", null);
assert.equal(files.size, 0, `網站包含非預期檔案：${[...files].join("、")}`);

// Go 啟動時同步註冊兩個函式，之後持續等待呼叫，不等它結束。
vm.runInThisContext(runtime, {filename: "wasm_exec.js"});
const go = new globalThis.Go();
const {instance} = await WebAssembly.instantiate(wasm, go.importObject);
void go.run(instance);
assert.equal(globalThis.twyieldInit(new Uint8Array(data)), "", "試算引擎初始化失敗");

function plan(k, required = "", years = 3) {
  const query = `monthly=30000&years=${years}&k=${k}` + (required ? `&required=${required}:100` : "");
  const p = JSON.parse(globalThis.twyieldPlan(query));
  assert(!p.error, `試算失敗：${p.error}`);
  assert(p.dataDate === view.dataDate && p.total === view.rows.length, "試算資料與總表不符");
  assert(p.monthly === 30000 && p.years === years && p.spread === k, "試算參數有誤");
  assert(p.candidates === null || Array.isArray(p.candidates), "候選清單格式有誤");
  if (p.warn && !required && (p.candidates?.length ?? 0) < k) {
    console.warn(`候選股不足：${p.warn}`);
    return p;
  }
  assert(!p.warn && p.holdings?.length >= k && p.capital > 0, p.warn || "試算未產生配置");
  assert(Math.abs(p.holdings.reduce((sum, h) => sum + h.cost, 0) - p.capital) < 0.01, "持股金額合計與本金不符");
  assert(p.net / 12 >= p.monthly * (1 - 1e-9), "平均每月實領金額不足");
  assert(p.byMonth.length === 12 && Math.abs(p.byMonth.reduce((a, b) => a + b, 0) - p.net) < 0.01,
    "各月入帳合計與全年實領金額不符");
  for (const h of p.holdings) {
    assert(Number.isSafeInteger(h.shares) && h.shares > 0, `${h.code} 股數有誤`);
    // 分散上限：少買一股後（只買一股時就是這一股）不超過本金的 1/k
    assert(h.cost > 0 && Math.max(h.shares - 1, 1) * h.price * k <= p.capital * (1 + 1e-12) + 1e-7,
      `${h.code} 持股金額有誤或超出分散上限`);
  }
  if (required) {
    assert(p.required?.[required] === 100 && p.holdings.some(h => h.code === required && h.shares >= 100),
      `未滿足必選股 ${required} 的最低股數`);
  }
  return p;
}

for (const years of [1, 3]) {
  if (years > view.paidYears) continue;
  const result = plan(3, "", years);
  if (!result.candidates?.length) continue;
  const candidate = result.candidates.find(c => !result.holdings?.some(h => h.code === c.code));
  plan(Math.min(3, result.candidates.length), (candidate ?? result.candidates[0]).code, years);
}
console.log(`網站檢查通過，資料日期 ${view.dataDate}，共 ${view.rows.length} 檔。`);
