package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

const (
	lspWriteQueueSize    = 32
	lspDefaultWriteLimit = 5 * time.Second
	lspReplyWriteTimeout = 3 * time.Second
)

type sessionScopeCtxKey struct{}

// WithSessionScope attaches a Hoxi session ID to ctx so persistent LSP servers
// are isolated per session and torn down together via ForgetSession.
func WithSessionScope(ctx context.Context, sessionID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return ctx
	}
	return context.WithValue(ctx, sessionScopeCtxKey{}, sid)
}

// SessionScopeFromContext returns the trimmed session ID attached to ctx.
func SessionScopeFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sid, _ := ctx.Value(sessionScopeCtxKey{}).(string)
	return strings.TrimSpace(sid)
}

// LaunchSpec describes a language server command before session confinement.
type LaunchSpec struct {
	SessionID   string
	ServerID    string
	WorktreeDir string
	ProjectRoot string
	BinaryPath  string
	Args        []string
	BaseEnv     []string
}

// ConfinedLaunch carries the sandbox-wrapped executable, sanitized environment,
// and an optional cleanup hook invoked after the server process exits.
type ConfinedLaunch struct {
	BinaryPath string
	Args       []string
	Env        []string
	Cleanup    func()
}

// ProcessConfiner wraps an LSP launch in session-scoped OS confinement and
// sanitized environment variables. Returning an error fails closed.
type ProcessConfiner func(ctx context.Context, spec LaunchSpec) (ConfinedLaunch, error)

// ManagerOption configures optional Manager behavior.
type ManagerOption func(*Manager)

// WithConfiner enforces session-scoped process confinement on every LSP launch.
func WithConfiner(fn ProcessConfiner) ManagerOption {
	return func(m *Manager) {
		m.confiner = fn
	}
}

type writeReq struct {
	frame []byte
	done  chan error
}

func (c *lspClient) writeLoop() {
	defer close(c.writerDone)
	for {
		select {
		case <-c.closed:
			return
		case req := <-c.writeCh:
			_, err := c.stdin.Write(req.frame)
			req.done <- err
			if err != nil {
				c.closeStdin()
				return
			}
		}
	}
}

func (c *lspClient) closeStdin() {
	c.stdinOnce.Do(func() {
		if c.stdin != nil {
			_ = c.stdin.Close()
		}
	})
}

func (c *lspClient) runCleanup() {
	c.cleanupOnce.Do(func() {
		if c.cleanupFn != nil {
			c.cleanupFn()
		}
	})
}

// abortWedgedTransport breaks out of a blocked stdin.Write by closing stdin
// and terminating the wedged LSP process group immediately so writeLoop exits
// without leaking goroutines or corrupting subsequent JSON-RPC framing.
func (c *lspClient) abortWedgedTransport() {
	if c == nil {
		return
	}
	c.transportAborted.Store(true)
	c.closeStdin()
	if c.cmd != nil && c.cmd.Process != nil {
		_ = subproc.KillProcessGroup(c.cmd)
	}
	go c.Close()
}

func (c *lspClient) writeMessage(ctx context.Context, payload any) error {
	if c == nil {
		return errors.New("lsp client unavailable")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), lspDefaultWriteLimit)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.isAlive() || c.transportAborted.Load() {
		return errors.New("lsp server closed")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	frame := make([]byte, len(header)+len(body))
	copy(frame, header)
	copy(frame[len(header):], body)

	req := writeReq{
		frame: frame,
		done:  make(chan error, 1),
	}

	// Phase 1: enqueue. Cancelling while queued leaves wire framing intact.
	select {
	case c.writeCh <- req:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.closed:
		return errors.New("lsp server closed")
	case <-c.writerDone:
		return errors.New("lsp writer stopped")
	}

	// Phase 2: wait for the single writer goroutine to flush frame to stdin.
	select {
	case err := <-req.done:
		return err
	case <-ctx.Done():
		c.abortWedgedTransport()
		return ctx.Err()
	case <-c.closed:
		return errors.New("lsp server closed")
	case <-c.writerDone:
		select {
		case err := <-req.done:
			return err
		default:
			return errors.New("lsp writer stopped")
		}
	}
}

var lspSecretValueRe = regexp.MustCompile(`^(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_\w{20,}|glpat-[\w-]{20,}|npm_[A-Za-z0-9]{30,}|xox[abeprs]-[\w-]{10,}|sk-[\w-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|hf_[A-Za-z0-9]{30,})$|^[A-Za-z][A-Za-z0-9+.-]*://[^/@\s:]+:[^/@\s]+@`)

var lspBlockedEnvNames = map[string]bool{
	"GIT_ASKPASS":                    true,
	"SSH_ASKPASS":                    true,
	"SSH_AUTH_SOCK":                  true,
	"GPG_AGENT_INFO":                 true,
	"KUBECONFIG":                     true,
	"LD_PRELOAD":                     true,
	"DYLD_INSERT_LIBRARIES":          true,
	"DYLD_FORCE_FLAT_NAMESPACE":      true,
	"BASH_ENV":                       true,
	"ENV":                            true,
	"ZDOTDIR":                        true,
	"PYTHONSTARTUP":                  true,
	"PERL5OPT":                       true,
	"RUBYOPT":                        true,
	"AWS_ACCESS_KEY_ID":              true,
	"AWS_SECRET_ACCESS_KEY":          true,
	"AWS_SESSION_TOKEN":              true,
	"GOOGLE_APPLICATION_CREDENTIALS": true,
	"ANTHROPIC_API_KEY":              true,
	"ANTHROPIC_AUTH_TOKEN":           true,
	"OPENAI_API_KEY":                 true,
	"GEMINI_API_KEY":                 true,
	"GOOGLE_API_KEY":                 true,
	"GITHUB_TOKEN":                   true,
	"GH_TOKEN":                       true,
	"NPM_TOKEN":                      true,
}

func isBlockedLSPEnv(name, value string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "" {
		return true
	}
	if lspBlockedEnvNames[upper] {
		return true
	}
	for _, suffix := range []string{"_API_KEY", "_SECRET", "_SECRET_KEY", "_TOKEN", "_PASSWORD", "_PASSWD", "_PRIVATE_KEY", "_AUTH_TOKEN", "_CREDENTIALS"} {
		if strings.HasSuffix(upper, suffix) {
			return true
		}
	}
	if lspSecretValueRe.MatchString(strings.TrimSpace(value)) {
		return true
	}
	return false
}

func sanitizedLSPEnv() []string {
	return sanitizeLSPEnvList(os.Environ())
}

func sanitizeLSPEnvList(env []string) []string {
	out := make([]string, 0, len(env)+4)
	for _, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || isBlockedLSPEnv(name, value) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"GOTELEMETRY=off",
		"PYTHONDONTWRITEBYTECODE=1",
	)
	return out
}
