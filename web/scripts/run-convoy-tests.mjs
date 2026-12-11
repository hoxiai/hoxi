// Run each real-DOM suite in its own Chrome profile so module stores and localStorage are isolated.
import { readdirSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { spawnSync } from "node:child_process";
const root = new URL("../", import.meta.url);
const suites = readdirSync(new URL("src/__tests__/", root)).filter(name => /^convoy-.*\.browser\.tsx$/.test(name)).sort();
if (!suites.length) throw new Error("No convoy browser suites found");
for (const name of suites) {
  console.log(`[convoy] ${name}`);
  const test = spawnSync(process.execPath, ["scripts/run-browser-test.mjs", `src/__tests__/${name}`, "--production"],
    { cwd: fileURLToPath(root), stdio: "inherit" });
  if (test.error) throw test.error;
  if (test.status !== 0) process.exit(test.status ?? 1);
}
console.log(`[convoy] ${suites.length} browser suites passed`);
