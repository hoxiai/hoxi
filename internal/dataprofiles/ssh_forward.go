package dataprofiles

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

const (
	MaxSSHForwardsPerSession   = 4
	MaxSSHForwardsTotal        = 12
	MinSSHLocalForwardPort     = 1024
	DefaultSSHForwardTTLMin    = 30
	MaxSSHForwardTTLMin        = 120
	sshForwardStartupWaitDelay = 250 * time.Millisecond
)

// SSHPortForward describes one active loopback-only SSH port forward bound on
// 127.0.0.1 and linked to a session + TTL lease.
type SSHPortForward struct {
	ID         string `json:"id"`
	ProfileID  string `json:"profile"`
	SessionID  string `json:"sessionID,omitempty"`
	RemoteHost string `json:"remoteHost"`
	RemotePort int    `json:"remotePort"`
	LocalHost  string `json:"localHost"`
	LocalPort  int    `json:"localPort"`
	PreviewURL string `json:"previewUrl"`
	CreatedAt  int64  `json:"createdAt"`
	ExpiresAt  int64  `json:"expiresAt"`
}

type sshForwardHandle struct {
	info        SSHPortForward
	cancel      context.CancelFunc
	timer       *time.Timer
	tempKeyPath string
	done        chan struct{}
}

// NormalizeSSHForwardRemoteHost enforces the loopback-only anti-pivoting
// boundary: only 127.0.0.1, ::1, and localhost are permitted as remote forward
// destinations. Empty defaults to 127.0.0.1.
func NormalizeSSHForwardRemoteHost(raw string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "", "127.0.0.1":
		return "127.0.0.1", true
	case "::1", "[::1]":
		return "::1", true
	case "localhost":
		return "localhost", true
	default:
		return "", false
	}
}

func validateForwardPorts(remotePort, localPort int) error {
	if remotePort < 1 || remotePort > 65535 {
		return fmt.Errorf("remotePort must be between 1 and 65535 (got %d)", remotePort)
	}
	if localPort != 0 && (localPort < MinSSHLocalForwardPort || localPort > 65535) {
		return fmt.Errorf("localPort must be 0 or between %d and 65535 (got %d)", MinSSHLocalForwardPort, localPort)
	}
	return nil
}

func allocateLoopbackPort(requested int) (int, error) {
	addr := fmt.Sprintf("127.0.0.1:%d", requested)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return 0, fmt.Errorf("failed to bind local 127.0.0.1 port: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	if !ok || tcpAddr.Port <= 0 {
		return 0, errors.New("could not determine bound loopback port")
	}
	return tcpAddr.Port, nil
}

func formatSSHForwardTarget(remoteHost string, remotePort int) string {
	if remoteHost == "::1" {
		return fmt.Sprintf("[::1]:%d", remotePort)
	}
	return fmt.Sprintf("%s:%d", remoteHost, remotePort)
}

func generateForwardID() string {
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	return "fwd_" + hex.EncodeToString(buf)
}

func buildSanitizedSSHCommand(ctx context.Context, sshBin string, args []string, tempKeyPath, keyPath string) *exec.Cmd {
	cmd := subproc.CommandContext(ctx, sshBin, args...)
	env := sanitizedDBEnv()
	env = append(env, "SSH_ASKPASS=", "DISPLAY=")
	for _, k := range []string{"HOME", "USERPROFILE"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			env = append(env, k+"="+v)
		}
	}
	if sock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK")); sock != "" && tempKeyPath == "" && strings.TrimSpace(keyPath) == "" {
		env = append(env, "SSH_AUTH_SOCK="+sock)
	}
	cmd.Env = env
	return cmd
}

func (s *Service) startDefaultForwardProcess(
	ctx context.Context,
	prof Profile,
	remoteHost string,
	remotePort, localPort int,
) (int, func(), chan struct{}, string, error) {
	sshBin, err := s.resolveSSHBinary()
	if err != nil {
		return 0, nil, nil, "", err
	}
	host := strings.TrimSpace(prof.Host)
	if host == "" || strings.HasPrefix(host, "-") {
		return 0, nil, nil, "", fmt.Errorf("invalid ssh host on profile %q", prof.ID)
	}
	boundPort, err := allocateLoopbackPort(localPort)
	if err != nil {
		return 0, nil, nil, "", err
	}

	var tempKeyPath string
	if strings.TrimSpace(prof.PrivateKey) != "" {
		f, fErr := os.CreateTemp("", "hoxi-sshkey-*")
		if fErr != nil {
			return 0, nil, nil, "", fmt.Errorf("failed to allocate ephemeral SSH key file: %w", fErr)
		}
		tempKeyPath = f.Name()
		_ = f.Chmod(0o600)
		_, _ = f.WriteString(strings.TrimSpace(prof.PrivateKey) + "\n")
		_ = f.Close()
	}

	fwdSpec := fmt.Sprintf("127.0.0.1:%d:%s", boundPort, formatSSHForwardTarget(remoteHost, remotePort))
	args := buildBaseSSHArgs(prof, tempKeyPath)
	args = append(args,
		"-N", "-T",
		"-o", "ExitOnForwardFailure=yes",
		"-L", fwdSpec,
		"--", host,
	)

	procCtx, cancel := context.WithCancel(context.Background())
	cmd := buildSanitizedSSHCommand(procCtx, sshBin, args, tempKeyPath, prof.KeyPath)
	if err := cmd.Start(); err != nil {
		cancel()
		if tempKeyPath != "" {
			_ = os.Remove(tempKeyPath)
		}
		return 0, nil, nil, "", fmt.Errorf("failed to start ssh port forward: %s", redactProfileSecrets(err.Error(), prof))
	}

	done := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = cmd.Wait()
		if tempKeyPath != "" {
			_ = os.Remove(tempKeyPath)
		}
		close(done)
	}()

	select {
	case <-done:
		cancel()
		msg := "ssh port forward exited immediately"
		if exitErr != nil {
			msg = redactProfileSecrets(exitErr.Error(), prof)
		}
		return 0, nil, nil, "", fmt.Errorf("ssh_forward_port on %s failed: %s", prof.ID, msg)
	case <-ctx.Done():
		cancel()
		<-done
		return 0, nil, nil, "", ctx.Err()
	case <-time.After(sshForwardStartupWaitDelay):
	}
	return boundPort, cancel, done, tempKeyPath, nil
}

func (s *Service) invokeSSHForwardPort(ctx context.Context, prof Profile, req InvokeRequest) (map[string]any, error) {
	if prof.Kind != KindSSH {
		return nil, fmt.Errorf("profile %q is kind %q, not ssh", prof.ID, prof.Kind)
	}
	remoteHost, ok := NormalizeSSHForwardRemoteHost(req.RemoteHost)
	if !ok {
		return nil, fmt.Errorf("refused non-loopback remoteHost %q: only 127.0.0.1, ::1, and localhost are allowed to prevent internal network pivoting", req.RemoteHost)
	}
	if err := validateForwardPorts(req.RemotePort, req.LocalPort); err != nil {
		return nil, err
	}

	sessionID := strings.TrimSpace(req.SessionID)
	ttlMin := req.TTLMinutes
	if ttlMin <= 0 {
		ttlMin = DefaultSSHForwardTTLMin
	}
	if ttlMin > MaxSSHForwardTTLMin {
		ttlMin = MaxSSHForwardTTLMin
	}

	// Check idempotent reuse, serialize duplicate in-flight spawns, and reserve
	// quota slots under s.fwdMu before spawning an SSH process so parallel calls
	// cannot bypass reuse or quota limits.
	fwdKey := fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", sessionID, prof.ID, remoteHost, req.RemotePort, req.LocalPort)
	var (
		starter func(ctx context.Context, prof Profile, remoteHost string, remotePort, localPort int) (int, context.CancelFunc, chan struct{}, error)
		readyCh chan struct{}
	)
	for {
		s.fwdMu.Lock()
		if s.forwards == nil {
			s.forwards = make(map[string]*sshForwardHandle)
		}
		if s.pendingFwdBySession == nil {
			s.pendingFwdBySession = make(map[string]int)
		}
		if s.pendingFwdKeys == nil {
			s.pendingFwdKeys = make(map[string]chan struct{})
		}
		sessionCount := 0
		for _, h := range s.forwards {
			if h.info.SessionID == sessionID && h.info.ProfileID == prof.ID &&
				h.info.RemoteHost == remoteHost && h.info.RemotePort == req.RemotePort &&
				(req.LocalPort == 0 || h.info.LocalPort == req.LocalPort) {
				info := h.info
				s.fwdMu.Unlock()
				return map[string]any{
					"id":         info.ID,
					"profile":    info.ProfileID,
					"sessionID":  info.SessionID,
					"remoteHost": info.RemoteHost,
					"remotePort": info.RemotePort,
					"localHost":  info.LocalHost,
					"localPort":  info.LocalPort,
					"previewUrl": info.PreviewURL,
					"expiresAt":  info.ExpiresAt,
					"reused":     true,
				}, nil
			}
			if sessionID != "" && h.info.SessionID == sessionID {
				sessionCount++
			}
		}
		if waitCh, inflight := s.pendingFwdKeys[fwdKey]; inflight {
			s.fwdMu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if len(s.forwards)+s.pendingFwdTotal >= MaxSSHForwardsTotal {
			s.fwdMu.Unlock()
			return nil, fmt.Errorf("reached host limit of %d active SSH port forwards; close one with ssh_stop_forward first", MaxSSHForwardsTotal)
		}
		if sessionID != "" && sessionCount+s.pendingFwdBySession[sessionID] >= MaxSSHForwardsPerSession {
			s.fwdMu.Unlock()
			return nil, fmt.Errorf("reached session limit of %d active SSH port forwards; close one with ssh_stop_forward first", MaxSSHForwardsPerSession)
		}
		readyCh = make(chan struct{})
		s.pendingFwdKeys[fwdKey] = readyCh
		s.pendingFwdTotal++
		if sessionID != "" {
			s.pendingFwdBySession[sessionID]++
		}
		starter = s.forwardStarter
		s.fwdMu.Unlock()
		break
	}
	releaseReservation := func(inserted bool, id string, handle *sshForwardHandle) {
		s.fwdMu.Lock()
		if inserted && handle != nil {
			if s.forwards == nil {
				s.forwards = make(map[string]*sshForwardHandle)
			}
			s.forwards[id] = handle
		}
		s.pendingFwdTotal--
		if sessionID != "" {
			s.pendingFwdBySession[sessionID]--
			if s.pendingFwdBySession[sessionID] <= 0 {
				delete(s.pendingFwdBySession, sessionID)
			}
		}
		delete(s.pendingFwdKeys, fwdKey)
		close(readyCh)
		s.fwdMu.Unlock()
	}

	var (
		localPort   int
		cancel      context.CancelFunc
		done        chan struct{}
		tempKeyPath string
		err         error
	)
	if starter != nil {
		localPort, cancel, done, err = starter(ctx, prof, remoteHost, req.RemotePort, req.LocalPort)
	} else {
		localPort, cancel, done, tempKeyPath, err = s.startDefaultForwardProcess(ctx, prof, remoteHost, req.RemotePort, req.LocalPort)
	}
	if err != nil {
		releaseReservation(false, "", nil)
		return nil, err
	}

	now := time.Now()
	ttl := time.Duration(ttlMin) * time.Minute
	info := SSHPortForward{
		ID:         generateForwardID(),
		ProfileID:  prof.ID,
		SessionID:  sessionID,
		RemoteHost: remoteHost,
		RemotePort: req.RemotePort,
		LocalHost:  "127.0.0.1",
		LocalPort:  localPort,
		PreviewURL: fmt.Sprintf("http://127.0.0.1:%d", localPort),
		CreatedAt:  now.UnixMilli(),
		ExpiresAt:  now.Add(ttl).UnixMilli(),
	}

	handle := &sshForwardHandle{
		info:        info,
		cancel:      cancel,
		tempKeyPath: tempKeyPath,
		done:        done,
	}
	handle.timer = time.AfterFunc(ttl, func() {
		_, _ = s.StopForward(info.ID, "")
	})

	releaseReservation(true, info.ID, handle)

	if done != nil {
		go func(id string, ch chan struct{}) {
			<-ch
			s.fwdMu.Lock()
			if cur, ok := s.forwards[id]; ok && cur == handle {
				delete(s.forwards, id)
				if cur.timer != nil {
					cur.timer.Stop()
				}
			}
			s.fwdMu.Unlock()
		}(info.ID, done)
	}

	return map[string]any{
		"id":         info.ID,
		"profile":    info.ProfileID,
		"sessionID":  info.SessionID,
		"remoteHost": info.RemoteHost,
		"remotePort": info.RemotePort,
		"localHost":  info.LocalHost,
		"localPort":  info.LocalPort,
		"previewUrl": info.PreviewURL,
		"expiresAt":  info.ExpiresAt,
		"reused":     false,
	}, nil
}

// ListForwards returns active loopback SSH port forwards (optionally filtered
// by sessionID), sorted oldest first.
func (s *Service) ListForwards(sessionID string) []SSHPortForward {
	if s == nil {
		return nil
	}
	sid := strings.TrimSpace(sessionID)
	s.fwdMu.Lock()
	out := make([]SSHPortForward, 0, len(s.forwards))
	for _, h := range s.forwards {
		if sid != "" && h.info.SessionID != sid {
			continue
		}
		out = append(out, h.info)
	}
	s.fwdMu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// StopForward closes a single active forward by ID. When sessionID is non-empty,
// only a forward belonging to that session may be stopped.
func (s *Service) StopForward(id, sessionID string) (SSHPortForward, bool) {
	if s == nil {
		return SSHPortForward{}, false
	}
	cleanID := strings.TrimSpace(id)
	sid := strings.TrimSpace(sessionID)
	if cleanID == "" {
		return SSHPortForward{}, false
	}
	s.fwdMu.Lock()
	h, ok := s.forwards[cleanID]
	if !ok || (sid != "" && h.info.SessionID != sid) {
		s.fwdMu.Unlock()
		return SSHPortForward{}, false
	}
	delete(s.forwards, cleanID)
	s.fwdMu.Unlock()
	teardownForwardHandle(h)
	return h.info, true
}

// StopForwardsBySession tears down all active forwards owned by sessionID.
func (s *Service) StopForwardsBySession(sessionID string) int {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return 0
	}
	sid := strings.TrimSpace(sessionID)
	s.fwdMu.Lock()
	var victims []*sshForwardHandle
	for id, h := range s.forwards {
		if h.info.SessionID == sid {
			delete(s.forwards, id)
			victims = append(victims, h)
		}
	}
	s.fwdMu.Unlock()
	for _, h := range victims {
		teardownForwardHandle(h)
	}
	return len(victims)
}

// StopForwardsByProfile tears down all active forwards using profileID (e.g. when deleted).
func (s *Service) StopForwardsByProfile(profileID string) int {
	if s == nil || strings.TrimSpace(profileID) == "" {
		return 0
	}
	pid := strings.TrimSpace(profileID)
	s.fwdMu.Lock()
	var victims []*sshForwardHandle
	for id, h := range s.forwards {
		if h.info.ProfileID == pid {
			delete(s.forwards, id)
			victims = append(victims, h)
		}
	}
	s.fwdMu.Unlock()
	for _, h := range victims {
		teardownForwardHandle(h)
	}
	return len(victims)
}

// CloseAllForwards tears down every active SSH port forward on host shutdown.
func (s *Service) CloseAllForwards() int {
	if s == nil {
		return 0
	}
	s.fwdMu.Lock()
	victims := make([]*sshForwardHandle, 0, len(s.forwards))
	for id, h := range s.forwards {
		delete(s.forwards, id)
		victims = append(victims, h)
	}
	s.fwdMu.Unlock()
	for _, h := range victims {
		teardownForwardHandle(h)
	}
	return len(victims)
}

func teardownForwardHandle(h *sshForwardHandle) {
	if h == nil {
		return
	}
	if h.timer != nil {
		h.timer.Stop()
	}
	if h.cancel != nil {
		h.cancel()
	}
	if h.tempKeyPath != "" {
		_ = os.Remove(h.tempKeyPath)
	}
}

func (s *Service) invokeSSHStopForward(req InvokeRequest) (map[string]any, error) {
	id := strings.TrimSpace(req.ForwardID)
	if id == "" {
		active := s.ListForwards(req.SessionID)
		return map[string]any{"forwards": active, "count": len(active)}, nil
	}
	stopped, ok := s.StopForward(id, req.SessionID)
	if !ok {
		return map[string]any{"id": id, "stopped": false}, fmt.Errorf("port forward %q not found in this session", id)
	}
	return map[string]any{"id": stopped.ID, "stopped": true, "forward": stopped}, nil
}

func (s *Service) invokeSSHListForwards(req InvokeRequest) (map[string]any, error) {
	active := s.ListForwards(req.SessionID)
	return map[string]any{"forwards": active, "count": len(active)}, nil
}

func (s *Service) handleForwardsRoute(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items := s.ListForwards(r.URL.Query().Get("sessionID"))
		writeProfileJSON(w, http.StatusOK, map[string]any{"forwards": items})
	case http.MethodDelete:
		q := r.URL.Query()
		if q.Get("all") == "1" || q.Get("all") == "true" {
			stopped := s.CloseAllForwards()
			writeProfileJSON(w, http.StatusOK, map[string]any{"stopped": stopped, "forwards": s.ListForwards("")})
			return
		}
		if sid := strings.TrimSpace(q.Get("sessionID")); sid != "" && strings.TrimSpace(q.Get("id")) == "" {
			stopped := s.StopForwardsBySession(sid)
			writeProfileJSON(w, http.StatusOK, map[string]any{"stopped": stopped, "forwards": s.ListForwards("")})
			return
		}
		id := strings.TrimSpace(q.Get("id"))
		if id == "" && strings.HasPrefix(r.URL.Path, "/api/hoxi/dataprofiles/forwards/") {
			id = strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hoxi/dataprofiles/forwards/"), "/")
		}
		if id == "" {
			writeProfileJSON(w, http.StatusBadRequest, map[string]any{"error": "id, sessionID, or all=1 is required"})
			return
		}
		_, ok := s.StopForward(id, "")
		writeProfileJSON(w, http.StatusOK, map[string]any{"stopped": ok, "forwards": s.ListForwards("")})
	default:
		writeProfileJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}
