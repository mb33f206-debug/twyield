// 每個分頁只載入一次試算引擎。計算期間，網頁仍可搜尋、捲動和調整欄位。
"use strict";
const version = self.location.search;
importScripts("./wasm_exec.js" + version);

async function binary(path) {
  const response = await fetch(path + version);
  if (!response.ok) throw new Error("找不到試算檔案，請稍後重新整理。");
  return response.arrayBuffer();
}

async function start() {
  const go = new Go();
  const [module, data] = await Promise.all([
    binary("./planner.wasm").then(bytes => WebAssembly.instantiate(bytes, go.importObject)),
    binary("./data/planner.bin")
  ]);
  go.run(module.instance).catch(() => { throw new Error("試算引擎已停止"); });
  const error = self.twyieldInit(new Uint8Array(data));
  if (error) throw new Error(error);
}

let ready;
self.onmessage = async ({data: {id, query}}) => {
  try {
    await (ready ??= start());
    const result = JSON.parse(self.twyieldPlan(query));
    self.postMessage({id, result, error: result.error});
  } catch (err) {
    ready = null;
    self.postMessage({id, error: "試算失敗，請重新整理後再試。" + err.message});
  }
};
