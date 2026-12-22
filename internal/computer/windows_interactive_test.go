//go:build windows

package computer

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

// This test reads and sends input only to its own window on an unlocked desktop.
func TestWindowsInteractiveWindowInspection(t *testing.T) {
	if os.Getenv("HOXI_WINDOWS_INTERACTIVE_TEST") != "1" {
		t.Skip("requires an unlocked interactive Windows desktop")
	}
	const script = `Add-Type -AssemblyName System.Windows.Forms
$form = New-Object System.Windows.Forms.Form
$form.Text = 'Hoxi Windows inspection test'
$form.StartPosition = 'CenterScreen'
$form.Width = 520; $form.Height = 320
$button = New-Object System.Windows.Forms.Button
$button.Text = 'Hoxi test button'; $button.Width = 180; $button.Height = 40
$button.Left = 24; $button.Top = 24
$edit = New-Object System.Windows.Forms.TextBox
$edit.AccessibleName = 'Hoxi test text'; $edit.Width = 260
$edit.Left = 24; $edit.Top = 84
$pwd = New-Object System.Windows.Forms.TextBox
$pwd.AccessibleName = 'Hoxi secret password'; $pwd.Width = 260
$pwd.Left = 24; $pwd.Top = 132
$pwd.UseSystemPasswordChar = $true
$pwd.Text = 'secret-pass'
$button.Add_Click({ $edit.Text = 'clicked' })
$form.Controls.Add($button)
$form.Controls.Add($edit)
$form.Controls.Add($pwd)
$form.Add_Shown({ $form.Activate() })
[void]$form.ShowDialog()`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := subproc.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-Command", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	backend := nativeBackend{}
	var target App
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		apps, err := backend.Apps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, app := range apps {
			if app.PID == cmd.Process.Pid {
				target = app
				break
			}
		}
		if target.PID != 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if target.PID == 0 {
		t.Fatal("test window did not appear on the interactive desktop")
	}

	service := newService(backend)
	defer service.Stop()
	scope := Scope{SessionID: "ses_windows_fixture", Directory: t.TempDir()}
	if _, err := service.Authorize(ctx, scope, target.ID); err != nil {
		t.Fatalf("authorize Windows fixture: %v", err)
	}

	ocrTrue := true
	snapshot, err := service.ObserveWithOptions(ctx, scope, "", ObserveOptions{
		Image: true, Annotate: true, OCR: &ocrTrue,
	})
	if err != nil {
		t.Fatalf("inspect and capture test window: %v", err)
	}
	if len(snapshot.Windows) == 0 || len(snapshot.Elements) == 0 || snapshot.Image == "" || snapshot.Width < 1 || snapshot.Height < 1 || !snapshot.Annotated {
		t.Fatalf("incomplete interactive snapshot: windows=%d elements=%d image=%t size=%dx%d annotated=%v",
			len(snapshot.Windows), len(snapshot.Elements), snapshot.Image != "", snapshot.Width, snapshot.Height, snapshot.Annotated)
	}
	window, ok := snapshotWindow(snapshot, "")
	if !ok || window.Title != "Hoxi Windows inspection test" {
		t.Fatalf("refusing input: selected window is not the owned fixture: %+v", window)
	}

	var btnID, editID int
	var secureEl *Element
	for i := range snapshot.Elements {
		row := snapshot.Elements[i]
		if row.Secure {
			if row.Name != "" || row.Value != "" {
				t.Fatalf("Windows password field leaked text/value: %+v", row)
			}
			cp := row
			secureEl = &cp
		}
		if row.Name == "Hoxi test button" {
			btnID = row.ID
		}
		if row.Name == "Hoxi test text" {
			editID = row.ID
		}
	}
	if btnID == 0 || editID == 0 || secureEl == nil {
		t.Fatalf("expected button(%d), edit(%d), and redacted password(%v): %+v", btnID, editID, secureEl != nil, snapshot.Elements)
	}

	// Native pre-downscale region capture
	zoomSnap, err := service.ObserveWithOptions(ctx, scope, window.ID, ObserveOptions{
		Image:  true,
		Region: &Rect{X: 0, Y: 0, Width: 260, Height: 160},
	})
	if err != nil || zoomSnap.Region == nil || zoomSnap.Width < 1 || zoomSnap.Height < 1 {
		t.Fatalf("Windows region capture failed: region=%+v w=%d h=%d err=%v", zoomSnap.Region, zoomSnap.Width, zoomSnap.Height, err)
	}

	// Background UIA semantic click, then semantic Unicode text replacement
	fresh, err := service.Observe(ctx, scope, window.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	findIDs := func(elements []Element) (int, int) {
		var b, e int
		for _, row := range elements {
			if row.Name == "Hoxi test button" {
				b = row.ID
			}
			if row.Name == "Hoxi test text" {
				e = row.ID
			}
		}
		return b, e
	}
	btnID, editID = findIDs(fresh.Elements)
	clickReceipt, err := service.ExecuteAndObserve(ctx, scope, Action{
		Action: "click", ObservationID: fresh.ObservationID, WindowID: window.ID, ElementID: btnID,
	}, false, false)
	if err != nil || clickReceipt.Snapshot == nil {
		t.Fatalf("Windows semantic click failed: %v (receipt=%+v)", err, clickReceipt)
	}
	const text = "Hoxi fixture 中文"
	btnID, editID = findIDs(clickReceipt.Snapshot.Elements)
	batchReceipt, err := service.ExecuteBatch(ctx, scope, clickReceipt.Snapshot.ObservationID, window.ID, []Action{
		{Action: "type", ElementID: editID, Text: text, Clear: true},
	}, ObserveOptions{}, false)
	if err != nil {
		t.Fatalf("Windows semantic batch failed: %v (receipt=%+v)", err, batchReceipt)
	}
	if batchReceipt.CompletedSteps != 1 || batchReceipt.Snapshot == nil {
		t.Fatalf("unexpected Windows batch receipt: %+v", batchReceipt)
	}
	var gotVal string
	for _, row := range batchReceipt.Snapshot.Elements {
		if row.Name == "Hoxi test text" {
			gotVal = row.Value
		}
	}
	if gotVal != text {
		t.Fatalf("semantic batch did not set Unicode text: got %q, want %q", gotVal, text)
	}

	// Focusing the password box must refuse foreground typing
	pb := relativeBounds(secureEl.Bounds, window.Bounds)
	if err := backend.Input(ctx, target, window, Action{Action: "click", X: pb.X + pb.Width/2, Y: pb.Y + pb.Height/2}); err != nil {
		t.Fatalf("click password field: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := backend.Input(ctx, target, window, Action{Action: "type", Text: "should-be-blocked"}); err == nil || err.Error() != "secure_field_requires_manual_input" {
		t.Fatalf("expected focused Windows password field to reject type, got %v", err)
	}

	t.Logf("Windows live fixture verified: SoM(%v), OCR(%v), region(%dx%d), semantic batch(%v), and password-field refusal",
		snapshot.Annotated, snapshot.OCRApplied, zoomSnap.Width, zoomSnap.Height, batchReceipt.StepTiers)
}
