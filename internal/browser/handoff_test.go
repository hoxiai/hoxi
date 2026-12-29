package browser

import (
	"testing"
	"time"
)

func TestDetectHandoffSignalNeedsLoginAndHumanVerify(t *testing.T) {
	loginCases := []struct {
		url, title, text string
	}{
		{"https://login.1688.com/member/signin.htm", "1688登录", ""},
		{"https://work.1688.com/passport/login", "Sign in", ""},
		{"https://work.1688.com/offer/list", "工作台", "您的登录已失效，请重新登录"},
		{"https://shop.example.com/admin", "Dashboard", "Session expired. Please sign in to continue."},
	}
	for _, tc := range loginCases {
		sig, ok := DetectHandoffSignal(tc.url, tc.title, tc.text)
		if !ok || sig.Reason != HandoffReasonNeedsLogin {
			t.Errorf("expected needs_login for url=%q text=%q, got ok=%v sig=%+v", tc.url, tc.text, ok, sig)
		}
	}

	verifyCases := []struct {
		url, title, text string
	}{
		{"https://sec.1688.com/punish?x=1", "安全验证", ""},
		{"https://work.1688.com/offer/edit", "商品编辑", "请按住滑块拖动到最右边完成安全验证"},
		{"https://example.com/challenge-platform", "Just a moment", "Verify you are human"},
		{"https://example.com/item", "Store", "Complete the CAPTCHA to continue"},
	}
	for _, tc := range verifyCases {
		sig, ok := DetectHandoffSignal(tc.url, tc.title, tc.text)
		if !ok || sig.Reason != HandoffReasonNeedsHumanVerify {
			t.Errorf("expected needs_human_verify for url=%q text=%q, got ok=%v sig=%+v", tc.url, tc.text, ok, sig)
		}
	}

	// Normal authenticated pages must NOT trigger false positives.
	normalCases := []struct {
		url, title, text string
	}{
		{"https://work.1688.com/offer/list", "1688 卖家工作台", "在售商品 42 件，待处理订单 3 笔"},
		{"http://127.0.0.1:5400/products", "Products", "Inventory and pricing overview"},
	}
	for _, tc := range normalCases {
		if sig, ok := DetectHandoffSignal(tc.url, tc.title, tc.text); ok {
			t.Errorf("unexpected false positive handoff for %q: %+v", tc.url, sig)
		}
	}
}

func TestBrowserHandoffTriggerAndResumeLifecycle(t *testing.T) {
	svc := New()
	defer svc.Close()

	var events []HandoffRecord
	svc.SetHandoffListener(func(rec HandoffRecord) {
		events = append(events, rec)
	})

	rec, doneCh := svc.TriggerHandoff(HandoffRequest{
		SessionID:     "ses_handoff_1",
		Directory:     t.TempDir(),
		AppID:         "1688",
		StoreID:       "store-1688-default",
		WorkflowRunID: "wfr_abc",
		Reason:        HandoffReasonNeedsLogin,
		URL:           "https://login.1688.com/member/signin.htm",
		Title:         "1688登录",
	})
	if rec.ID == "" || rec.Status != HandoffStatusWaitingHuman || rec.Reason != HandoffReasonNeedsLogin {
		t.Fatalf("unexpected triggered handoff: %+v", rec)
	}
	if active := svc.ListHandoffs("ses_handoff_1", true); len(active) != 1 {
		t.Fatalf("expected 1 active handoff, got %+v", active)
	}

	// User completes login and clicks "return control".
	resumed, err := svc.ResumeHandoff(rec.ID)
	if err != nil {
		t.Fatalf("ResumeHandoff: %v", err)
	}
	if resumed.Status != HandoffStatusResumed || resumed.ResumedAt <= 0 {
		t.Fatalf("expected resumed handoff, got %+v", resumed)
	}
	select {
	case got := <-doneCh:
		if got.Status != HandoffStatusResumed {
			t.Fatalf("expected resumed on doneCh, got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for handoff doneCh")
	}
	if active := svc.ListHandoffs("ses_handoff_1", true); len(active) != 0 {
		t.Fatalf("expected 0 active handoffs after resume, got %+v", active)
	}
	if len(events) != 2 || events[0].Status != HandoffStatusWaitingHuman || events[1].Status != HandoffStatusResumed {
		t.Fatalf("expected waiting_human -> resumed listener transitions, got %+v", events)
	}
}
