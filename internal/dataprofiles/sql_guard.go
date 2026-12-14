package dataprofiles

import "github.com/hoxiai/hoxi/internal/dataprofiles/policy"

// ValidateSingleSQLStatement ensures raw contains exactly one SQL statement
// (allowing an optional trailing semicolon) with balanced comments and quotes.
func ValidateSingleSQLStatement(raw string) error {
	return policy.ValidateSingleSQLStatement(raw)
}

// IsReadOnlySQL reports whether raw is a single, side-effect-free read query.
func IsReadOnlySQL(raw string) (bool, string) {
	return policy.IsReadOnlySQL(raw)
}

// IsReadOnlySSHCommand validates that cmd is a single, shell-operator-free
// inspection command that does not read secret/credential paths.
func IsReadOnlySSHCommand(cmd string) (bool, string) {
	return policy.IsReadOnlySSHCommand(cmd)
}

// IsSafeSSHReadPath validates that remotePath is a clean absolute POSIX path
// without control characters, traversal segments, or sensitive credential locations.
func IsSafeSSHReadPath(remotePath string) (bool, string) {
	return policy.IsSafeSSHReadPath(remotePath)
}
