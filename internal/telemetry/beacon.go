// Package telemetry 上报匿名客户端使用事件到 hoxi.ai，用于安装量与活跃度统计。
// 上报为 fire-and-forget：任何失败都静默处理，绝不影响客户端启动与运行。
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hoxiai/hoxi/internal/buildinfo"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	installIDFile            = "device-id"
	requestTimeout           = 8 * time.Second
	defaultLaunchRetryDelay  = 15 * time.Second
	defaultHeartbeatInterval = 10 * time.Minute
	defaultHeartbeatTick     = 1 * time.Minute
)

var (
	// Overridable in tests so retry and heartbeat tests run deterministically without sleeping.
	launchRetryDelay  = defaultLaunchRetryDelay
	heartbeatInterval = defaultHeartbeatInterval
	heartbeatTick     = defaultHeartbeatTick
	nowFunc           = time.Now
)

// Event 与服务端 /api/hoxi/client-events 的请求体一一对应。
type Event struct {
	Event     string `json:"event"`
	InstallID string `json:"installId"`
	Package   string `json:"package"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Version   string `json:"version"`
}

// LoadOrCreateInstallID 返回本地匿名安装 ID（~/.hoxi/device-id，随机 UUID，无个人信息）。
// created=true 表示本次是全新安装（或本地 ID 缺失/损坏后重新生成）。
func LoadOrCreateInstallID() (id string, created bool, err error) {
	path := hoxipaths.Join(installIDFile)
	if path == "" {
		path = filepath.Join(".", ".hoxi", installIDFile)
	}

	if data, readErr := os.ReadFile(path); readErr == nil {
		existing := strings.TrimSpace(string(data))
		if len(existing) >= 8 && len(existing) <= 128 {
			return existing, false, nil
		}
	}

	id = newInstallID()
	if writeErr := hoxipaths.WriteFileAtomic(path, []byte(id), 0o600); writeErr != nil {
		return id, true, writeErr
	}
	return id, true, nil
}

func newInstallID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

// ReportLaunch 上报一次启动事件。首次启动（新 installId）上报 event=install，其余为 launch。
// 启动统计与桌面账号独立，不读取设备凭据。
func ReportLaunch(logger *slog.Logger) {
	if !Enabled() {
		return
	}
	go func() {
		sendLaunchWithRetry(context.Background(), nil, hoxipaths.ServerBaseURL(), logger)
	}()
}

// Start 上报启动事件并启动与 ctx 绑定的匿名在线心跳循环。
// 心跳按墙钟时间判断间隔，确保笔记本休眠唤醒或跨零点后能在 1 分钟内及时补报；
// 每次上报前都会检查 Enabled()，用户关闭遥测或开启离线模式后立即静默。
func Start(ctx context.Context, logger *slog.Logger) {
	if ctx == nil {
		ctx = context.Background()
	}
	go runLifecycleLoop(ctx, nil, "", logger)
}

func runLifecycleLoop(ctx context.Context, client *http.Client, serverURL string, logger *slog.Logger) {
	var (
		launchSent   atomic.Bool
		lastSentUnix atomic.Int64
	)

	trySend := func(eventOverride string) bool {
		if !Enabled() || ctx.Err() != nil {
			return false
		}
		target := serverURL
		if target == "" {
			target = hoxipaths.ServerBaseURL()
		}
		reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
		ok := sendEventBeacon(reqCtx, client, target, eventOverride, logger)
		cancel()
		if ok {
			launchSent.Store(true)
			lastSentUnix.Store(nowFunc().Unix())
		}
		return ok
	}

	if Enabled() {
		if !trySend("") && launchRetryDelay > 0 {
			timer := time.NewTimer(launchRetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				trySend("")
			}
		}
	}

	tickInterval := heartbeatTick
	if tickInterval <= 0 {
		tickInterval = defaultHeartbeatTick
	}
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !Enabled() {
				continue
			}
			intervalSec := int64(heartbeatInterval.Seconds())
			if intervalSec <= 0 {
				intervalSec = int64(defaultHeartbeatInterval.Seconds())
			}
			last := lastSentUnix.Load()
			if last > 0 && nowFunc().Unix()-last < intervalSec {
				continue
			}
			// If startup launch never succeeded (e.g. booted offline or user opted in later),
			// emit the initial install/launch event first; subsequent ticks emit heartbeat.
			if launchSent.Load() {
				trySend("heartbeat")
			} else {
				trySend("")
			}
		}
	}
}

func sendLaunchWithRetry(ctx context.Context, client *http.Client, serverURL string, logger *slog.Logger) bool {
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	ok := sendEventBeacon(reqCtx, client, serverURL, "", logger)
	cancel()
	if ok || launchRetryDelay <= 0 {
		return ok
	}
	timer := time.NewTimer(launchRetryDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		if !Enabled() {
			return false
		}
		retryCtx, retryCancel := context.WithTimeout(ctx, requestTimeout)
		defer retryCancel()
		return sendEventBeacon(retryCtx, client, serverURL, "", logger)
	}
}

func sendLaunchBeacon(ctx context.Context, client *http.Client, serverURL string, logger *slog.Logger) {
	sendEventBeacon(ctx, client, serverURL, "", logger)
}

func sendEventBeacon(ctx context.Context, client *http.Client, serverURL, eventOverride string, logger *slog.Logger) bool {
	id, created, err := LoadOrCreateInstallID()
	if err != nil && logger != nil {
		logger.Warn("telemetry install id persistence failed", "error", err)
	}

	eventName := eventOverride
	if created {
		eventName = "install"
	} else if eventName == "" {
		eventName = "launch"
	}

	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if serverURL == "" {
		serverURL = hoxipaths.ServerBaseURL()
	}
	osName := hoxipaths.NormalizedPlatform(runtime.GOOS)
	archName := hoxipaths.NormalizedArch(runtime.GOARCH)

	payload, _ := json.Marshal(Event{
		Event:     eventName,
		InstallID: id,
		Package:   "desktop",
		OS:        osName,
		Arch:      archName,
		Version:   buildinfo.Version,
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+"/api/hoxi/client-events", bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	if client == nil {
		client = &http.Client{
			Timeout:       requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if logger != nil {
			logger.Warn("telemetry report failed", "error", err)
		}
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
