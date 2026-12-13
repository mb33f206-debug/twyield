// 只有靜態版載入。查詢參數中的持股和月領金額只傳入本機的 Web Worker。
window.twyieldPages = (() => {
  "use strict";
  let version = "", worker, nextID = 0;
  const pending = new Map();
  // missingOK：檔案不存在（404）時回傳 null，不當成讀取失敗。
  async function data(file, missingOK) {
    const response = await fetch("./data/" + file + ".json" + version, {cache: "no-cache"});
    if (missingOK && response.status === 404) return null;
    if (!response.ok) throw new Error("讀取網站資料失敗，請稍後重新整理。");
    return response.json();
  }

  function failWorker() {
    worker?.terminate();
    worker = null;
    for (const task of pending.values()) task.reject(new Error("試算引擎載入失敗，請重新整理或換用支援 WebAssembly 的瀏覽器。"));
    pending.clear();
  }
  function plan(query) {
    if (!worker) {
      worker = new Worker("./planner-worker.js" + version);
      worker.onerror = worker.onmessageerror = failWorker;
      worker.onmessage = ({data: {id, result, error}}) => {
        const task = pending.get(id);
        if (!task) return;
        pending.delete(id);
        if (error) task.reject(new Error(error));
        else task.resolve(result);
      };
    }
    return new Promise((resolve, reject) => {
      const id = ++nextID;
      pending.set(id, {resolve, reject});
      worker.postMessage({id, query});
    });
  }

  async function read(path) {
    const url = new URL(path, location.href);
    switch (url.pathname) {
      case "/api/status": {
        const status = await data("status");
        version = "?v=" + encodeURIComponent(status.viewBuilt);
        return status;
      }
      case "/api/view": return data("view");
      case "/api/plan": return plan(url.search.slice(1));
      case "/api/stock": {
        const code = url.searchParams.get("code") || "";
        if (/^[A-Z0-9]{2,}$/.test(code)) {
          // 沒有任何代號用這兩個字開頭時，檔案本來就不存在：同樣是找不到，重新整理也沒用
          const stocks = await data("stocks/" + code.slice(0, 2), true);
          if (stocks && Object.hasOwn(stocks, code)) return stocks[code];
        }
        throw new Error("找不到這個代號");
      }
      default: throw new Error("靜態網站不支援此操作");
    }
  }
  return {read};
})();
