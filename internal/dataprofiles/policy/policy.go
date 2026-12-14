// Package policy provides pure, side-effect-free classification and guard rules
// for Hoxi data profile operations (HTTP, SQL, and SSH). It is a Tier 0 base
// package so both canonical history recovery and runner/shellpolicy approval
// gates share one single source of truth without importing the stateful
// internal/dataprofiles domain service.
package policy

import (
	"fmt"
	"strings"
)

const (
	KindHTTPAPI  = "http_api"
	KindSQLite   = "sqlite"
	KindPostgres = "postgres"
	KindMySQL    = "mysql"
	KindSSH      = "ssh"

	TierStandard   = "standard"
	TierProduction = "production"
)

// ActionInput holds normalized hoxi_data tool fields for read-only vs mutating
// action classification.
type ActionInput struct {
	Action       string
	Method       string
	Query        string
	Command      string
	Path         string
	AllowOptions bool
}

// IsReadOnlyHTTPMethod reports whether method is a side-effect-free HTTP verb.
func IsReadOnlyHTTPMethod(method string, allowOptions bool) bool {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" || m == "GET" || m == "HEAD" {
		return true
	}
	return allowOptions && m == "OPTIONS"
}

// IsMutatingAction reports whether a hoxi_data tool action may mutate remote or
// local state, or access unsafe/sensitive targets. Profile-level controls (such
// as production SSH tier or non-ReadOnly SSH profiles) are enforced separately
// by host and runner approval gates.
func IsMutatingAction(in ActionInput) bool {
	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "list", "test", "ssh_list_forwards":
		return false
	case "http_request":
		return !IsReadOnlyHTTPMethod(in.Method, in.AllowOptions)
	case "sql_query":
		ro, _ := IsReadOnlySQL(in.Query)
		return !ro
	case "ssh_exec":
		ro, _ := IsReadOnlySSHCommand(in.Command)
		return !ro
	case "ssh_read_file":
		ro, _ := IsSafeSSHReadPath(in.Path)
		return !ro
	default:
		return true
	}
}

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
