package dataprofiles

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultSSHTimeout = 25 * time.Second
	maxSSHOutputBytes = 64 * 1024
)

func (s *Service) invokeSSHExec(ctx context.Context, prof Profile, req InvokeRequest) (map[string]any, error) {
	if prof.Kind != KindSSH {
		return nil, fmt.Errorf("profile %q is kind %q, not ssh", prof.ID, prof.Kind)
	}
	cmdStr := strings.TrimSpace(req.Command)
	if cmdStr == "" {
		return nil, errors.New("command is required for ssh_exec")
	}
	if prof.ReadOnly {
		if ok, reason := IsReadOnlySSHCommand(cmdStr); !ok {
			return nil, fmt.Errorf("profile %q is configured as read-only: %s", prof.ID, reason)
		}
	}

	sshBin, err := s.resolveSSHBinary()
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(prof.Host)
	if host == "" {
		return nil, fmt.Errorf("ssh profile %q has no host configured", prof.ID)
	}
	if strings.HasPrefix(host, "-") {
		return nil, fmt.Errorf("invalid ssh host %q", host)
	}
	tempKeyPath, tempCertPath, cleanupAuth, err := prepareSSHAuthFiles(prof)
	if err != nil {
		return nil, err
	}
	defer cleanupAuth()

	args := buildBaseSSHArgs(prof, tempKeyPath, tempCertPath)
	args = append(args, "--", host, cmdStr)

	execCtx, cancel := withDefaultTimeout(ctx, defaultSSHTimeout)
	defer cancel()

	cmd := buildSanitizedSSHCommand(execCtx, sshBin, args, tempKeyPath, prof.KeyPath)

	stdout, stderr, runErr := runBoundedCmd(cmd, maxSSHOutputBytes)
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return nil, fmt.Errorf("ssh_exec on %s failed: %s", prof.ID, redactProfileSecrets(runErr.Error(), prof))
		}
	}

	cleanOut := redactProfileSecrets(stdout, prof)
	cleanErr := redactProfileSecrets(stderr, prof)
	truncated := len(stdout) >= maxSSHOutputBytes || len(stderr) >= maxSSHOutputBytes
	res := map[string]any{
		"profile":   prof.ID,
		"kind":      KindSSH,
		"exitCode":  exitCode,
		"stdout":    cleanOut,
		"stderr":    cleanErr,
		"truncated": truncated,
	}
	if exitCode != 0 {
		msg := strings.TrimSpace(cleanErr)
		if msg == "" {
			msg = strings.TrimSpace(cleanOut)
		}
		if msg == "" {
			msg = fmt.Sprintf("remote command exited with code %d", exitCode)
		}
		return res, fmt.Errorf("ssh_exec on %s exited with %d: %s", prof.ID, exitCode, msg)
	}
	return res, nil
}

func validateSSHProfileFields(in *Profile) error {
	in.Host = strings.TrimSpace(in.Host)
	in.Username = strings.TrimSpace(in.Username)
	in.KeyPath = strings.TrimSpace(in.KeyPath)
	in.PrivateKey = strings.TrimSpace(in.PrivateKey)
	in.CertificatePath = strings.TrimSpace(in.CertificatePath)
	in.Certificate = strings.TrimSpace(in.Certificate)
	in.Tier = normalizeTier(in.Tier)
	if in.Tier != TierStandard && in.Tier != TierProduction {
		return fmt.Errorf("invalid tier %q (expected standard|production)", in.Tier)
	}
	if in.Host == "" || strings.HasPrefix(in.Host, "-") || hasSSHControlChars(in.Host) {
		return errors.New("valid host is required for ssh profile")
	}
	if strings.HasPrefix(in.Username, "-") || hasSSHControlChars(in.Username) {
		return errors.New("invalid ssh username")
	}
	if strings.HasPrefix(in.KeyPath, "-") || hasSSHControlChars(in.KeyPath) {
		return errors.New("invalid ssh keyPath")
	}
	if strings.HasPrefix(in.CertificatePath, "-") || hasSSHControlChars(in.CertificatePath) || strings.ContainsRune(in.CertificatePath, '"') {
		return errors.New("invalid ssh certificatePath")
	}
	if strings.ContainsRune(in.PrivateKey, 0) || strings.ContainsRune(in.Certificate, 0) {
		return errors.New("invalid ssh key or certificate content")
	}
	if in.Port < 0 || in.Port > 65535 {
		return errors.New("port must be 1..65535")
	}
	return nil
}

func hasSSHControlChars(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func expandSSHLocalPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			return filepath.Join(home, trimmed[2:])
		}
	}
	return trimmed
}

func formatSSHCertificateFileOpt(path string) string {
	if strings.ContainsAny(path, " \t") {
		return fmt.Sprintf("CertificateFile=%q", path)
	}
	return "CertificateFile=" + path
}

func writeEphemeralSSHFile(pattern, content string) (string, error) {
	f, err := os.CreateTemp("", pattern)
	if err != nil {
		return "", err
	}
	name := f.Name()
	_ = f.Chmod(0o600)
	if _, err := f.WriteString(strings.TrimSpace(content) + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func prepareSSHAuthFiles(prof Profile) (tempKeyPath, tempCertPath string, cleanup func(), err error) {
	var once sync.Once
	cleanup = func() {
		once.Do(func() {
			if tempKeyPath != "" {
				_ = os.Remove(tempKeyPath)
			}
			if tempCertPath != "" {
				_ = os.Remove(tempCertPath)
			}
		})
	}
	if strings.TrimSpace(prof.PrivateKey) != "" {
		tempKeyPath, err = writeEphemeralSSHFile("hoxi-sshkey-*", prof.PrivateKey)
		if err != nil {
			cleanup()
			return "", "", func() {}, fmt.Errorf("failed to allocate ephemeral SSH key file: %w", err)
		}
	}
	if strings.TrimSpace(prof.Certificate) != "" {
		tempCertPath, err = writeEphemeralSSHFile("hoxi-sshcert-*", prof.Certificate)
		if err != nil {
			cleanup()
			return "", "", func() {}, fmt.Errorf("failed to allocate ephemeral SSH certificate file: %w", err)
		}
	}
	return tempKeyPath, tempCertPath, cleanup, nil
}

func buildBaseSSHArgs(prof Profile, tempKeyPath, tempCertPath string) []string {
	args := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15",
		"-o", "StrictHostKeyChecking=accept-new",
	}
	if prof.Port > 0 {
		args = append(args, "-p", strconv.Itoa(prof.Port))
	}
	if tempKeyPath != "" {
		args = append(args, "-o", "IdentitiesOnly=yes", "-i", tempKeyPath)
	} else if kp := expandSSHLocalPath(prof.KeyPath); kp != "" {
		args = append(args, "-o", "IdentitiesOnly=yes", "-i", kp)
	}
	if tempCertPath != "" {
		args = append(args, "-o", formatSSHCertificateFileOpt(tempCertPath))
	} else if cp := expandSSHLocalPath(prof.CertificatePath); cp != "" {
		args = append(args, "-o", formatSSHCertificateFileOpt(cp))
	}
	if user := strings.TrimSpace(prof.Username); user != "" && !strings.HasPrefix(user, "-") {
		args = append(args, "-l", user)
	}
	return args
}

func (s *Service) resolveSSHBinary() (string, error) {
	if s.sshBin != "" {
		return s.sshBin, nil
	}
	bin, err := exec.LookPath("ssh")
	if err != nil || bin == "" {
		return "", errors.New("ssh CLI is not installed in PATH on this host")
	}
	return bin, nil
}

func runBoundedCmd(cmd *exec.Cmd, maxBytes int) (stdout, stderr string, err error) {
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", err
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = outPipe.Close()
		return "", "", err
	}
	if err := cmd.Start(); err != nil {
		_ = outPipe.Close()
		_ = errPipe.Close()
		return "", "", err
	}
	var outBuf, errBuf bytes.Buffer
	doneOut := make(chan struct{})
	doneErr := make(chan struct{})
	go func() {
		_, _ = io.Copy(&outBuf, io.LimitReader(outPipe, int64(maxBytes)))
		_, _ = io.Copy(io.Discard, outPipe)
		close(doneOut)
	}()
	go func() {
		_, _ = io.Copy(&errBuf, io.LimitReader(errPipe, int64(maxBytes)))
		_, _ = io.Copy(io.Discard, errPipe)
		close(doneErr)
	}()
	<-doneOut
	<-doneErr
	waitErr := cmd.Wait()
	return outBuf.String(), errBuf.String(), waitErr
}

func redactProfileSecrets(text string, prof Profile) string {
	secrets := make([]string, 0, 3+len(prof.Headers))
	for _, sec := range []string{prof.BearerToken, prof.Password, prof.PrivateKey} {
		if trimmed := strings.TrimSpace(sec); len(trimmed) >= 4 {
			secrets = append(secrets, trimmed)
		}
	}
	for _, hdrVal := range prof.Headers {
		if trimmed := strings.TrimSpace(hdrVal); len(trimmed) >= 4 {
			secrets = append(secrets, trimmed)
		}
	}
	sort.Slice(secrets, func(i, j int) bool {
		if len(secrets[i]) != len(secrets[j]) {
			return len(secrets[i]) > len(secrets[j])
		}
		return secrets[i] < secrets[j]
	})
	out := text
	for _, sec := range secrets {
		out = redactSecret(out, sec)
	}
	return out
}
