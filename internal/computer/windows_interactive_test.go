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
$form.Width = 500; $form.Height = 300
$button = New-Object System.Windows.Forms.Button
$button.Text = 'Hoxi test button'; $button.Width = 180; $button.Height = 40
$button.Left = 24; $button.Top = 24
$edit = New-Object System.Windows.Forms.TextBox
$edit.AccessibleName = 'Hoxi test text'; $edit.Width = 240
$edit.Left = 24; $edit.Top = 90
$button.Add_Click({ $edit.Text = 'clicked' })
$form.Controls.Add($button)
$form.Controls.Add($edit)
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
	snapshot, err := backend.Inspect(ctx, target, "", true)
	if err != nil {
		t.Fatalf("inspect and capture test window: %v", err)
	}
	if len(snapshot.Windows) == 0 || len(snapshot.Elements) == 0 || snapshot.Image == "" || snapshot.Width < 1 || snapshot.Height < 1 {
		t.Fatalf("incomplete interactive snapshot: windows=%d elements=%d image=%t size=%dx%d", len(snapshot.Windows), len(snapshot.Elements), snapshot.Image != "", snapshot.Width, snapshot.Height)
	}
	window, ok := snapshotWindow(snapshot, "")
	if !ok || window.Title != "Hoxi Windows inspection test" {
		t.Fatalf("refusing input: selected window is not the owned fixture: %+v", window)
	}
	read := func() Snapshot {
		t.Helper()
		state, err := backend.Inspect(ctx, target, window.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	element := func(state Snapshot, name string) Element {
		t.Helper()
		for _, row := range state.Elements {
			if row.Name == name {
				return row
			}
		}
		t.Fatalf("fixture element not found: %s", name)
		return Element{}
	}
	send := func(a Action) {
		t.Helper()
		if err := backend.Input(ctx, target, window, a); err != nil {
			t.Fatalf("fixture %s: %v", a.Action, err)
		}
	}
	click := func(row Element) {
		t.Helper()
		bounds := relativeBounds(row.Bounds, window.Bounds)
		x, y := bounds.X+bounds.Width/2, bounds.Y+bounds.Height/2
		if bounds.Width <= 0 || bounds.Height <= 0 || !pointIn(x, y, window.Bounds) {
			t.Fatalf("fixture has invalid target bounds: %+v", row.Bounds)
		}
		send(Action{Action: "click", X: x, Y: y})
	}
	click(element(snapshot, "Hoxi test button"))
	edit := element(read(), "Hoxi test text")
	if edit.Value != "clicked" {
		t.Fatalf("button click was not applied: got %q", edit.Value)
	}
	click(edit)
	send(Action{Action: "key", Key: "Control+a"})
	const text = "Hoxi fixture 中文"
	send(Action{Action: "type", Text: text})
	if value := element(read(), "Hoxi test text").Value; value != text {
		t.Fatalf("key and Unicode input did not replace the text: got %q", value)
	}
	t.Logf("owned fixture: screenshot, button click, Ctrl+A and Unicode input verified at %gx%g", window.Bounds.Width, window.Bounds.Height)
}
