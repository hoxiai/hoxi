//go:build windows

package computer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/windows"

	"github.com/hoxiai/hoxi/internal/subproc"
)

const (
	winWorkerIdleTTL      = 60 * time.Second
	winWorkerColdTimeout  = 18 * time.Second
	winWorkerWarmTimeout  = 8 * time.Second
	winWorkerMaxRespBytes = 24 << 20
)

type windowsWorkerProc struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdoutFd *os.File
	stdout   *bufio.Reader
	done     chan struct{}
}

type windowsWorkerManager struct {
	mu        sync.Mutex
	callMu    sync.Mutex
	proc      *windowsWorkerProc
	idleTimer *time.Timer
	idleGen   uint64
	inFlight  bool
}

var sharedWinWorker = &windowsWorkerManager{}

func ensureWinWorkerScriptFile() (string, error) {
	sum := sha256.Sum256([]byte(windowsAccessibility))
	name := "hoxi-win-uia-" + hex.EncodeToString(sum[:8]) + ".ps1"
	dir := filepath.Join(os.TempDir(), "hoxi-computer")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	scriptPath := filepath.Join(dir, name)
	if info, err := os.Lstat(scriptPath); err == nil && info.Mode().IsRegular() {
		if existing, rErr := os.ReadFile(scriptPath); rErr == nil && string(existing) == windowsAccessibility {
			return scriptPath, nil
		}
	}
	tmp, err := os.CreateTemp(dir, ".hoxi-win-uia-*.ps1")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(windowsAccessibility); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, scriptPath); err != nil {
		_ = os.Remove(tmpPath)
		// Another goroutine/process may have created the identical content-hashed file concurrently.
		if existing, rErr := os.ReadFile(scriptPath); rErr == nil && string(existing) == windowsAccessibility {
			return scriptPath, nil
		}
		return "", err
	}
	return scriptPath, nil
}

func (m *windowsWorkerManager) closeLocked() {
	m.idleGen++
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	if m.proc != nil {
		p := m.proc
		m.proc = nil
		_ = p.stdin.Close()
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		if p.stdoutFd != nil {
			_ = p.stdoutFd.Close()
		}
	}
}

func (m *windowsWorkerManager) Close() {
	m.mu.Lock()
	m.closeLocked()
	m.mu.Unlock()
}

func (m *windowsWorkerManager) resetIdleLocked() {
	m.idleGen++
	gen := m.idleGen
	if m.idleTimer != nil {
		m.idleTimer.Stop()
	}
	m.idleTimer = time.AfterFunc(winWorkerIdleTTL, func() {
		m.mu.Lock()
		if !m.inFlight && m.idleGen == gen {
			m.closeLocked()
		}
		m.mu.Unlock()
	})
}

func (m *windowsWorkerManager) startLocked() (*windowsWorkerProc, error) {
	scriptPath, err := ensureWinWorkerScriptFile()
	if err != nil {
		return nil, err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	executable := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := subproc.Command(executable, "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", scriptPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stdout = pw
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = pr.Close()
		_ = pw.Close()
		return nil, err
	}
	_ = pw.Close()
	p := &windowsWorkerProc{
		cmd:      cmd,
		stdin:    stdin,
		stdoutFd: pr,
		stdout:   bufio.NewReaderSize(pr, 64*1024),
		done:     make(chan struct{}),
	}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	m.proc = p
	return p, nil
}

func readLineBounded(ctx context.Context, r *bufio.Reader, maxBytes int, onCancel func()) ([]byte, error) {
	type readRes struct {
		line []byte
		err  error
	}
	ch := make(chan readRes, 1)
	go func() {
		var buf bytes.Buffer
		for {
			part, isPrefix, err := r.ReadLine()
			if len(part) > 0 {
				if buf.Len()+len(part) > maxBytes {
					ch <- readRes{err: errors.New("accessibility_budget_exceeded")}
					return
				}
				buf.Write(part)
			}
			if err != nil {
				ch <- readRes{err: err}
				return
			}
			if !isPrefix {
				ch <- readRes{line: buf.Bytes()}
				return
			}
		}
	}()
	select {
	case res := <-ch:
		return res.line, res.err
	case <-ctx.Done():
		if onCancel != nil {
			onCancel()
		}
		return nil, ctx.Err()
	}
}

func (m *windowsWorkerManager) Call(ctx context.Context, req map[string]any, out any) error {
	m.callMu.Lock()
	defer m.callMu.Unlock()

	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	m.mu.Lock()
	m.inFlight = true
	m.idleGen++
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	proc := m.proc
	cold := false
	if proc != nil {
		select {
		case <-proc.done:
			m.closeLocked()
			proc = nil
		default:
		}
	}
	if proc == nil {
		cold = true
		proc, err = m.startLocked()
		if err != nil {
			m.inFlight = false
			m.mu.Unlock()
			return errors.New("accessibility_inspection_unavailable")
		}
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.inFlight = false
		if m.proc == proc {
			m.resetIdleLocked()
		}
		m.mu.Unlock()
	}()

	killWorker := func() {
		m.mu.Lock()
		if m.proc == proc {
			m.closeLocked()
		}
		m.mu.Unlock()
	}

	if cold {
		readyCtx, readyCancel := context.WithTimeout(ctx, winWorkerColdTimeout)
		line, rErr := readLineBounded(readyCtx, proc.stdout, 64*1024, killWorker)
		readyCancel()
		if rErr != nil {
			killWorker()
			return errors.New("accessibility_inspection_unavailable")
		}
		var ready struct {
			Ready bool `json:"ready"`
		}
		if json.Unmarshal(bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf}), &ready) != nil || !ready.Ready {
			killWorker()
			return errors.New("accessibility_inspection_unavailable")
		}
	}

	callCtx, callCancel := context.WithTimeout(ctx, winWorkerWarmTimeout)
	defer callCancel()

	if _, err := proc.stdin.Write(payload); err != nil {
		killWorker()
		return errors.New("accessibility_inspection_unavailable")
	}

	line, err := readLineBounded(callCtx, proc.stdout, winWorkerMaxRespBytes, killWorker)
	if err != nil {
		killWorker()
		if errors.Is(err, errors.New("accessibility_budget_exceeded")) || err.Error() == "accessibility_budget_exceeded" {
			return errors.New("accessibility_budget_exceeded")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("accessibility_inspection_unavailable")
	}

	return json.Unmarshal(bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf}), out)
}
