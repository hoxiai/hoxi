package handoff

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/subproc"
)

type cliQuotaResponse struct {
	Quota         *LocalCLIQuotaSnapshot `json:"quota,omitempty"`
	CodexDirect   bool                   `json:"codexDirect,omitempty"`
	GeminiUsesAgy bool                   `json:"geminiUsesAgy,omitempty"`
}

type cliQuotaCall struct {
	done    chan struct{}
	res     cliQuotaResponse
	waiters int
	cancel  context.CancelFunc
}

// Keep network-backed CLI queries out of discovery, imports and handoff scans.
// A slow/offline provider must not delay the other provider or model selection.
func (g *Service) handleLocalCLIQuota(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	id := ExternalToolID(r.URL.Query().Get("toolID"))
	if id != ExternalToolCodex && id != ExternalToolGemini {
		writeJSONError(w, http.StatusBadRequest, "unsupported quota source")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	g.cacheMu.Lock()
	call := g.inFlightQuota[id]
	if call == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		call = &cliQuotaCall{
			done:    make(chan struct{}),
			waiters: 1,
			cancel:  cancel,
		}
		g.inFlightQuota[id] = call
		g.cacheMu.Unlock()
		go func(call *cliQuotaCall, id ExternalToolID, ctx context.Context, cancel context.CancelFunc) {
			defer cancel()
			var res cliQuotaResponse
			if id == ExternalToolCodex {
				res = g.readCodexQuota(ctx)
			} else {
				res = readAgyQuota(ctx)
			}
			g.cacheMu.Lock()
			call.res = res
			if g.inFlightQuota[id] == call {
				delete(g.inFlightQuota, id)
			}
			close(call.done)
			g.cacheMu.Unlock()
		}(call, id, ctx, cancel)
	} else {
		call.waiters++
		g.cacheMu.Unlock()
	}
	select {
	case <-call.done:
		writeJSON(w, http.StatusOK, call.res)
	case <-r.Context().Done():
		g.cacheMu.Lock()
		call.waiters--
		shouldCancel := call.waiters == 0
		if shouldCancel && g.inFlightQuota[id] == call {
			delete(g.inFlightQuota, id)
		}
		g.cacheMu.Unlock()
		if shouldCancel {
			call.cancel()
		}
		return
	}
}

// The official CLI owns login and transport. Do not inherit agent session
// bindings, shell hooks, API keys or a project's working directory.
func quotaCommandEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(name) {
		case "HOME", "USER", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "WINDIR", "PATH", "PATHEXT",
			"LANG", "LC_ALL", "TMP", "TEMP", "TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
			"CODEX_HOME", "ANTIGRAVITY_HOME", "GEMINI_HOME", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
			"SSL_CERT_FILE", "SSL_CERT_DIR":
			env = append(env, kv)
		}
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	return agentcli.WithUserBinPath(env)
}

const maxQuotaOutput = 512 << 10

func runQuotaCommand(ctx context.Context, bin string, args []string, exchange func(io.Writer, io.Reader) []byte) []byte {
	if bin == "" || !filepath.IsAbs(bin) || ctx.Err() != nil {
		return nil
	}
	env := quotaCommandEnv()
	if len(args) > 0 && args[0] == "usage" {
		var err error
		env, err = agentcli.WithAgyProxy(env)
		if err != nil {
			return nil
		}
	} else {
		env = agentcli.WithSystemProxy(env)
	}
	if runtime.GOOS == "windows" {
		if node, prefix, ok := agentcli.ResolveWindowsNodeShim(bin, env); ok {
			bin, args = node, append(prefix, args...)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := subproc.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.Dir = filepath.VolumeName(bin) + string(os.PathSeparator)
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	defer out.Close()
	if err := cmd.Start(); err != nil {
		return nil
	}
	// A launcher may leave its pipes open in a descendant on cancellation.
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	defer stop()
	var data []byte
	if exchange == nil {
		_ = in.Close()
		data, err = io.ReadAll(io.LimitReader(out, maxQuotaOutput+1))
	} else {
		data = exchange(in, io.LimitReader(out, maxQuotaOutput))
		_ = in.Close()
	}
	if err != nil || len(data) == 0 || len(data) > maxQuotaOutput {
		cancel()
	}
	if cmd.Wait() != nil || ctx.Err() != nil {
		return nil
	}
	return data
}
