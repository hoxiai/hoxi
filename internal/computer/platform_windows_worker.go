//go:build windows

package computer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf16"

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
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	done   chan struct{}
}

type windowsWorkerManager struct {
	mu        sync.Mutex
	callMu    sync.Mutex
	proc      *windowsWorkerProc
	idleTimer *time.Timer
}

var sharedWinWorker = &windowsWorkerManager{}

func (m *windowsWorkerManager) closeLocked() {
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
	}
}

func (m *windowsWorkerManager) Close() {
	m.mu.Lock()
	m.closeLocked()
	m.mu.Unlock()
}

func (m *windowsWorkerManager) resetIdleLocked() {
	if m.idleTimer != nil {
		m.idleTimer.Stop()
	}
	m.idleTimer = time.AfterFunc(winWorkerIdleTTL, func() {
		m.mu.Lock()
		m.closeLocked()
		m.mu.Unlock()
	})
}

func (m *windowsWorkerManager) startLocked() (*windowsWorkerProc, error) {
	script := utf16.Encode([]rune(windowsAccessibility))
	encoded := make([]byte, len(script)*2)
	for i, v := range script {
		binary.LittleEndian.PutUint16(encoded[2*i:], v)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	executable := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := subproc.Command(executable, "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(encoded))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	p := &windowsWorkerProc{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdoutPipe, 64*1024),
		done:   make(chan struct{}),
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
			m.mu.Unlock()
			return errors.New("accessibility_inspection_unavailable")
		}
	}
	m.mu.Unlock()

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

	m.mu.Lock()
	if m.proc == proc {
		m.resetIdleLocked()
	}
	m.mu.Unlock()

	return json.Unmarshal(bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf}), out)
}
