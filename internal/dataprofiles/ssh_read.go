package dataprofiles

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

const (
	MaxSSHReadLines     = 2000
	MaxSSHReadBytes     = 100 * 1024
	binaryProbeBytesLen = 8 * 1024
)

// IsSafeSSHReadPath validates that remotePath is a clean absolute POSIX path
// without control characters, path traversal segments, or sensitive credential
// locations.
func IsSafeSSHReadPath(remotePath string) (bool, string) {
	p := strings.TrimSpace(remotePath)
	if p == "" {
		return false, "remote path is required"
	}
	if !strings.HasPrefix(p, "/") {
		return false, "remote path must be an absolute path starting with '/'"
	}
	if len(p) > 512 {
		return false, "remote path exceeds 512 characters"
	}
	for _, r := range p {
		if r == 0 || r < 0x20 || r == 0x7f {
			return false, "remote path contains invalid control characters"
		}
		switch r {
		case ';', '`', '$', '|', '&', '<', '>':
			return false, "remote path contains disallowed shell metacharacters"
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false, "remote path must not contain '..' traversal segments"
		}
	}
	if isSensitiveSSHPath(p) {
		return false, fmt.Sprintf("reading sensitive path %q is blocked on SSH profiles", p)
	}
	return true, ""
}

func posixSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func looksBinaryBytes(data []byte) bool {
	probe := data
	if len(probe) > binaryProbeBytesLen {
		probe = probe[:binaryProbeBytesLen]
	}
	return bytes.IndexByte(probe, 0) >= 0
}

func (s *Service) invokeSSHReadFile(ctx context.Context, prof Profile, req InvokeRequest) (map[string]any, error) {
	if prof.Kind != KindSSH {
		return nil, fmt.Errorf("profile %q is kind %q, not ssh", prof.ID, prof.Kind)
	}
	remotePath := strings.TrimSpace(req.Path)
	if ok, reason := IsSafeSSHReadPath(remotePath); !ok {
		return nil, errors.New(reason)
	}

	maxBytes := req.MaxBytes
	if maxBytes <= 0 || maxBytes > MaxSSHReadBytes {
		maxBytes = MaxSSHReadBytes
	}
	if maxBytes < 1024 {
		maxBytes = 1024
	}
	tailLines := req.TailLines
	if tailLines < 0 {
		tailLines = 0
	}
	if tailLines > MaxSSHReadLines {
		tailLines = MaxSSHReadLines
	}

	sshBin, err := s.resolveSSHBinary()
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(prof.Host)
	if host == "" || strings.HasPrefix(host, "-") {
		return nil, fmt.Errorf("invalid ssh host on profile %q", prof.ID)
	}

	var tempKeyPath string
	if strings.TrimSpace(prof.PrivateKey) != "" {
		f, fErr := os.CreateTemp("", "hoxi-sshkey-*")
		if fErr != nil {
			return nil, fmt.Errorf("failed to allocate ephemeral SSH key file: %w", fErr)
		}
		tempKeyPath = f.Name()
		_ = f.Chmod(0o600)
		_, _ = f.WriteString(strings.TrimSpace(prof.PrivateKey) + "\n")
		_ = f.Close()
		defer func() { _ = os.Remove(tempKeyPath) }()
	}

	quotedPath := posixSingleQuote(remotePath)
	var remoteCmd string
	if tailLines > 0 {
		// Check existence/readability before piping to head so POSIX sh does not
		// mask tail's non-zero exit code with head's exit 0.
		remoteCmd = fmt.Sprintf(
			"if [ ! -e %s ]; then echo 'No such file' >&2; exit 1; elif [ -d %s ]; then echo 'Is a directory' >&2; exit 1; elif [ ! -r %s ]; then echo 'Permission denied' >&2; exit 1; fi; tail -n %d -- %s | head -c %d",
			quotedPath, quotedPath, quotedPath, tailLines, quotedPath, maxBytes+1,
		)
	} else {
		remoteCmd = fmt.Sprintf("head -c %d -- %s", maxBytes+1, quotedPath)
	}

	args := buildBaseSSHArgs(prof, tempKeyPath)
	args = append(args, "--", host, remoteCmd)

	execCtx, cancel := withDefaultTimeout(ctx, defaultSSHTimeout)
	defer cancel()

	cmd := buildSanitizedSSHCommand(execCtx, sshBin, args, tempKeyPath, prof.KeyPath)
	stdout, stderr, runErr := runBoundedCmd(cmd, maxBytes+1)
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			msg := strings.TrimSpace(redactProfileSecrets(stderr, prof))
			if msg == "" {
				msg = fmt.Sprintf("remote file read exited with code %d", exitErr.ExitCode())
			}
			return nil, fmt.Errorf("ssh_read_file on %s failed: %s", prof.ID, msg)
		}
		return nil, fmt.Errorf("ssh_read_file on %s failed: %s", prof.ID, redactProfileSecrets(runErr.Error(), prof))
	}

	rawBytes := []byte(stdout)
	if looksBinaryBytes(rawBytes) {
		return nil, fmt.Errorf("refusing to read binary file %s:%s", prof.ID, remotePath)
	}

	truncated := false
	if len(rawBytes) > maxBytes {
		rawBytes = rawBytes[:maxBytes]
		truncated = true
	}
	content := redactProfileSecrets(string(rawBytes), prof)
	lines := strings.Split(content, "\n")
	if len(lines) > MaxSSHReadLines {
		lines = lines[:MaxSSHReadLines]
		content = strings.Join(lines, "\n")
		truncated = true
	}
	lineCount := len(lines)
	if content == "" {
		lineCount = 0
	}

	return map[string]any{
		"profile":       prof.ID,
		"kind":          KindSSH,
		"path":          remotePath,
		"linesReturned": lineCount,
		"totalBytes":    len(content),
		"truncated":     truncated,
		"content":       content,
	}, nil
}

func buildBaseSSHArgs(prof Profile, tempKeyPath string) []string {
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
	} else if kp := strings.TrimSpace(prof.KeyPath); kp != "" {
		args = append(args, "-o", "IdentitiesOnly=yes", "-i", kp)
	}
	if user := strings.TrimSpace(prof.Username); user != "" && !strings.HasPrefix(user, "-") {
		args = append(args, "-l", user)
	}
	return args
}
