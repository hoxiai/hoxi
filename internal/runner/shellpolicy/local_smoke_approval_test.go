package shellpolicy

import "testing"

func TestLocalBrowserSmokeApproval(t *testing.T) {
	const smoke = `node --input-type=module <<'JS'
import { chromium } from '/tmp/cache/node_modules/playwright/index.mjs';
const origin = ` + "`http://127.0.0.1:${process.env.DEV_PORT}`" + `;
const browser = await chromium.launch({channel:'chrome'});
const page = await browser.newPage();
await page.goto(origin + '/models');
await page.screenshot({path:'test-results/model-directory.png'});
await browser.close();
JS`
	worktree := t.TempDir()
	trusted := ApprovalPolicy{Mode: ApprovalModeTrusted}
	withSource := "set -e; . ../.hq/topology.env; " + smoke
	if !approvalAutoApproves(req("bash", withSource), trusted, nil, worktree) {
		t.Fatal("trusted mode unexpectedly asked for the non-credential browser smoke fixture")
	}
	if sessionGrantRefusal(withSource) != SessionGrantRefusedOpaque {
		t.Fatal("a sourced shell command must not become an exact session grant")
	}
	if approvalAutoApproves(req("bash", "set -e; . ../.env; "+smoke), trusted, nil, worktree) {
		t.Fatal("the browser test does not waive approval for sourcing a secret file")
	}
}
