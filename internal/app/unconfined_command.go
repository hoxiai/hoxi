package app

import (
	"context"
	"runtime"

	"github.com/hoxiai/hoxi/internal/gateway"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *DesktopApp) configureUnconfinedCommand(gw *gateway.Gateway) {
	gw.SetUnconfinedCommandConfirmation(func(request context.Context, details string) (bool, error) {
		ctx := a.desktopContext()
		if ctx == nil || request.Err() != nil {
			return false, request.Err()
		}
		return askUnconfinedCommand(ctx, details)
	})
}

func askUnconfinedCommand(ctx context.Context, details string) (bool, error) {
	title := "Run this command once without a sandbox?"
	notice := "OS isolation is unavailable. This program and its children can access your files, credentials and network with your permissions. Only allow a command you trust.\n\nSource, working directory and arguments:"
	allow, deny := "Run once", "Cancel"
	if systemLocale() == "zh-CN" {
		title = "允许这条命令在沙箱外执行一次？"
		notice = "系统沙箱不可用。此程序及其子进程将以你的权限访问文件、凭据和网络。请仅允许你信任的命令\n\n来源、工作目录和命令参数："
		allow, deny = "仅运行一次", "取消"
	}
	if runtime.GOOS == "windows" {
		// Wails uses MB_YESNO and only the literal No selects button two.
		allow, deny = "Yes", "No"
	}
	answer, err := wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
		Type: wailsruntime.QuestionDialog, Title: title, Message: notice + "\n" + details,
		Buttons: []string{allow, deny}, DefaultButton: deny, CancelButton: deny,
	})
	return answer == allow, err
}
