// 從專案根目錄執行。第三個參數可指定另存公開行情，供隔週更新沿用。
import {execFileSync} from "node:child_process";
import {copyFileSync} from "node:fs";
import {join} from "node:path";

const [db = "bin/twyield.db", site = "bin/pages", seed] = process.argv.slice(2);
const goRoot = execFileSync("go", ["env", "GOROOT"], {encoding: "utf8"}).trim();
const args = ["run", ".", "pages", "-db", db, "-o", site];
if (seed) args.push("-seed", seed);
execFileSync("go", args, {stdio: "inherit"});
execFileSync("go", ["build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", join(site, "planner.wasm"), "."], {
  env: {...process.env, GOOS: "js", GOARCH: "wasm"}, stdio: "inherit"
});
copyFileSync(join(goRoot, "lib/wasm/wasm_exec.js"), join(site, "wasm_exec.js"));
copyFileSync(join(goRoot, "LICENSE"), join(site, "GO-LICENSE.txt"));
execFileSync(process.execPath, ["scripts/check-pages.mjs", site], {stdio: "inherit"});
