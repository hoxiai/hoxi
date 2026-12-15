package shellpolicy

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Execution-hijacking environment variables and tool flags that let otherwise
// routine utilities (tar, rsync, git, env/export) execute arbitrary commands or
// delete source files. Mirrors web/src/policy/exec-flag-risk.js.
var (
	execHijackEnvNames = setOf(
		"LD_PRELOAD",
		"LD_AUDIT",
		"DYLD_INSERT_LIBRARIES",
		"DYLD_FORCE_FLAT_NAMESPACE",
		"BASH_ENV",
		"ZDOTDIR",
		"FPATH",
		"PYTHONSTARTUP",
		"GIT_SSH_COMMAND",
		"GIT_EXEC_PATH",
		"GIT_EXTERNAL_DIFF",
		"GIT_ASKPASS",
		"SSH_ASKPASS",
		"GIT_EDITOR",
		"GIT_SEQUENCE_EDITOR",
	)

	execEnvAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\+?=`)

	nodeOptionsExecRe = regexp.MustCompile(`(?i)(?:^|\s)(?:-r|--require|--import|--loader|--experimental-loader|-e|--eval|-p|--print|--inspect(?:-brk|-wait)?)(?:=|\s|$)`)

	tarDeleteLongPrefixes = []string{
		"--remove-files",
	}

	tarExecLongPrefixes = []string{
		"--to-command",
		"--use-compress-program",
		"--checkpoint-action",
		"--rsh-command",
		"--rmt-command",
		"--info-script",
		"--new-volume-script",
	}

	tarOldClusterRe = regexp.MustCompile(`^[A-Za-z]+$`)

	rsyncDeleteLongPrefixes = []string{
		"--delete",
		"--del",
		"--remove-source-files",
		"--remove-sent-files",
	}

	rsyncExecLongPrefixes = []string{
		"--rsh",
		"--rsync-path",
	}

	gitUploadPackSubs = setOf("fetch", "ls-remote", "clone", "pull")
)

type execFlagRiskClass struct {
	deleteFlag    bool
	dynamicExec   bool
	nonExemptable bool
	deleteTargets []string
}

func (c execFlagRiskClass) any() bool {
	return c.deleteFlag || c.dynamicExec || c.nonExemptable
}

func (c *execFlagRiskClass) merge(other execFlagRiskClass) {
	c.deleteFlag = c.deleteFlag || other.deleteFlag
	c.dynamicExec = c.dynamicExec || other.dynamicExec
	c.nonExemptable = c.nonExemptable || other.nonExemptable
	if len(other.deleteTargets) > 0 {
		c.deleteTargets = append(c.deleteTargets, other.deleteTargets...)
	}
}

func isExecHijackAssignment(word string) bool {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return false
	}
	name := strings.TrimSuffix(word[:eq], "+")
	if !envVarAssignmentWordRe.MatchString(name + "=") {
		return false
	}
	upper := strings.ToUpper(name)
	if execHijackEnvNames[upper] {
		return true
	}
	if upper == "NODE_OPTIONS" {
		return nodeOptionsExecRe.MatchString(word[eq+1:])
	}
	// POSIX sh sources $ENV as a startup script when it points to a file path,
	// whereas routine build flags like ENV=production or ENV=staging are harmless.
	if upper == "ENV" {
		val := strings.TrimSpace(word[eq+1:])
		return strings.ContainsAny(val, `/\`) || strings.HasPrefix(val, ".") || strings.HasPrefix(val, "~")
	}
	return false
}

func hasExecFlagOrEnvRisk(command string) bool {
	return classifyExecFlagOrEnvRisk(command).any()
}

func classifyExecFlagOrEnvRisk(command string) execFlagRiskClass {
	var out execFlagRiskClass
	for _, segment := range splitCommandChain(command) {
		words := stripShellKeywords(shellWords(segment))
		if len(words) == 0 {
			continue
		}
		out.merge(classifySegmentExecFlagOrEnvRisk(words))
	}
	return out
}

func classifySegmentExecFlagOrEnvRisk(words []string) execFlagRiskClass {
	var out execFlagRiskClass
	i := 0
	for i < len(words) && execEnvAssignRe.MatchString(words[i]) {
		if isExecHijackAssignment(words[i]) {
			out.nonExemptable = true
		}
		i++
	}
	if i >= len(words) {
		return out
	}
	words = words[i:]

	// Scan wrappers (env, export, declare, typeset, nohup, time, exec, command, timeout)
	// for execution-hijacking assignments before checking the underlying command.
	for len(words) > 0 {
		base := normalizedExecBase(words[0])
		switch base {
		case "export", "declare", "typeset":
			for _, arg := range words[1:] {
				if isExecHijackAssignment(arg) {
					out.nonExemptable = true
				}
			}
			return out
		case "env":
			k := 1
			for k < len(words) {
				w := words[k]
				if execEnvAssignRe.MatchString(w) {
					if isExecHijackAssignment(w) {
						out.nonExemptable = true
					}
					k++
					continue
				}
				if w == "-i" || w == "-" || w == "--ignore-environment" || w == "-0" || w == "--null" ||
					strings.HasPrefix(w, "--unset=") || strings.HasPrefix(w, "--chdir=") {
					k++
					continue
				}
				if (w == "-u" || w == "--unset" || w == "-C" || w == "--chdir") && k+1 < len(words) {
					k += 2
					continue
				}
				if w == "-S" || w == "--split-string" {
					if k+1 < len(words) {
						split := shellWords(words[k+1])
						words = append(split, words[k+2:]...)
						k = 0
						continue
					}
					k++
					break
				}
				if strings.HasPrefix(w, "--split-string=") {
					split := shellWords(strings.TrimPrefix(w, "--split-string="))
					words = append(split, words[k+1:]...)
					k = 0
					continue
				}
				if w == "--" {
					k++
					break
				}
				break
			}
			words = words[k:]
			continue
		case "command":
			k := 1
			for k < len(words) {
				w := words[k]
				if w == "-v" || w == "-V" {
					return out
				}
				if w == "-p" {
					k++
					continue
				}
				if w == "--" {
					k++
					break
				}
				break
			}
			words = words[k:]
			continue
		case "exec":
			k := 1
			for k < len(words) {
				w := words[k]
				if w == "-c" || w == "-l" {
					k++
					continue
				}
				if w == "-a" && k+1 < len(words) {
					k += 2
					continue
				}
				if w == "--" {
					k++
					break
				}
				break
			}
			words = words[k:]
			continue
		case "time":
			k := 1
			for k < len(words) {
				w := words[k]
				if w == "-p" || w == "-l" || w == "-v" || w == "-h" || w == "--portability" || w == "--verbose" {
					k++
					continue
				}
				if (w == "-f" || w == "-o" || w == "--format" || w == "--output") && k+1 < len(words) {
					k += 2
					continue
				}
				if strings.HasPrefix(w, "--format=") || strings.HasPrefix(w, "--output=") {
					k++
					continue
				}
				if w == "--" {
					k++
					break
				}
				break
			}
			words = words[k:]
			continue
		case "nohup":
			k := 1
			if k < len(words) && words[k] == "--" {
				k++
			}
			words = words[k:]
			continue
		case "timeout", "gtimeout":
			end, ok := timeoutPrefixLength(words)
			if !ok {
				return out
			}
			words = words[end:]
			continue
		}
		break
	}
	if len(words) == 0 {
		return out
	}
	base := normalizedExecBase(words[0])
	args := words[1:]
	switch base {
	case "tar", "gtar", "bsdtar":
		out.merge(classifyTarArgs(args))
	case "rsync":
		out.merge(classifyRsyncArgs(args))
	case "git":
		out.merge(classifyGitExecArgs(args))
	}
	return out
}

func normalizedExecBase(word string) string {
	w := strings.ReplaceAll(word, `\`, "/")
	base := strings.ToLower(filepath.Base(w))
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		base = strings.TrimSuffix(base, ext)
	}
	return base
}

func matchLongFlagPrefix(arg string, prefixes []string) bool {
	lower := strings.ToLower(arg)
	for _, p := range prefixes {
		if lower == p || strings.HasPrefix(lower, p+"=") {
			return true
		}
	}
	return false
}

func classifyTarArgs(args []string) execFlagRiskClass {
	var out execFlagRiskClass
	var positional []string
	afterSep := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterSep && arg == "--" {
			afterSep = true
			continue
		}
		if afterSep {
			positional = append(positional, arg)
			continue
		}
		if matchLongFlagPrefix(arg, tarDeleteLongPrefixes) {
			out.deleteFlag = true
			continue
		}
		if matchLongFlagPrefix(arg, tarExecLongPrefixes) {
			out.dynamicExec = true
			continue
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") {
			if strings.ContainsAny(arg[1:], "IF") {
				out.dynamicExec = true
			}
			if arg == "-f" || arg == "-C" || arg == "-T" || arg == "-X" {
				i++
			}
			continue
		}
		if i == 0 && tarOldClusterRe.MatchString(arg) {
			if strings.ContainsAny(arg, "IF") {
				out.dynamicExec = true
			}
			if strings.ContainsRune(arg, 'f') {
				i++
			}
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
		}
	}
	if out.deleteFlag {
		out.deleteTargets = positional
	}
	return out
}

func classifyRsyncArgs(args []string) execFlagRiskClass {
	var out execFlagRiskClass
	var positional []string
	afterSep := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !afterSep && arg == "--" {
			afterSep = true
			continue
		}
		if afterSep {
			positional = append(positional, arg)
			continue
		}
		lower := strings.ToLower(arg)
		if matchLongFlagPrefix(lower, rsyncDeleteLongPrefixes) || strings.HasPrefix(lower, "--delete-") {
			out.deleteFlag = true
			continue
		}
		if matchLongFlagPrefix(lower, rsyncExecLongPrefixes) {
			out.dynamicExec = true
			if lower == "--rsh" || lower == "--rsync-path" {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") {
			if strings.ContainsRune(arg[1:], 'e') {
				out.dynamicExec = true
				if strings.HasSuffix(arg, "e") {
					i++
				}
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			switch lower {
			case "--exclude", "--include", "--exclude-from", "--include-from", "--files-from",
				"--filter", "--log-file", "--password-file", "--temp-dir", "--compare-dest",
				"--copy-dest", "--link-dest", "--backup-dir", "--suffix", "--chmod", "--chown",
				"--usermap", "--groupmap", "--bwlimit", "--port", "--address", "--out-format":
				i++
			}
			continue
		}
		positional = append(positional, arg)
	}
	if out.deleteFlag {
		out.deleteTargets = positional
	}
	return out
}

func classifyGitExecArgs(args []string) execFlagRiskClass {
	var out execFlagRiskClass
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		flag := args[i]
		if flag == "--" {
			return out
		}
		if flag == "--exec-path" && i+1 < len(args) {
			out.nonExemptable = true
			i += 2
			continue
		}
		if strings.HasPrefix(flag, "--exec-path=") {
			out.nonExemptable = true
			i++
			continue
		}
		if flag == "-C" || flag == "--git-dir" || flag == "--work-tree" || flag == "--namespace" {
			i += 2
			continue
		}
		if flag == "-c" || flag == "--config-env" {
			if i+1 < len(args) && isRiskyGitConfigEntry(args[i+1]) {
				out.nonExemptable = true
			}
			i += 2
			continue
		}
		if strings.HasPrefix(flag, "-c") && len(flag) > 2 {
			if isRiskyGitConfigEntry(flag[2:]) {
				out.nonExemptable = true
			}
		}
		if strings.HasPrefix(flag, "--config-env=") {
			if isRiskyGitConfigEntry(strings.TrimPrefix(flag, "--config-env=")) {
				out.nonExemptable = true
			}
		}
		i++
	}
	if i >= len(args) {
		return out
	}
	sub := strings.ToLower(args[i])
	rest := args[i+1:]
	for j := 0; j < len(rest); j++ {
		arg := rest[j]
		if arg == "--" {
			break
		}
		lower := strings.ToLower(arg)
		switch {
		case gitUploadPackSubs[sub]:
			if lower == "--upload-pack" || strings.HasPrefix(lower, "--upload-pack=") {
				out.dynamicExec = true
			}
			if sub == "ls-remote" && (arg == "-u" || (strings.HasPrefix(arg, "-u") && len(arg) > 2)) {
				out.dynamicExec = true
			}
			if sub == "clone" {
				if (arg == "-c" || lower == "--config") && j+1 < len(rest) {
					if isRiskyGitConfigEntry(rest[j+1]) {
						out.nonExemptable = true
					}
					j++
					continue
				}
				if strings.HasPrefix(arg, "-c") && len(arg) > 2 && isRiskyGitConfigEntry(arg[2:]) {
					out.nonExemptable = true
				}
				if strings.HasPrefix(lower, "--config=") && isRiskyGitConfigEntry(arg[len("--config="):]) {
					out.nonExemptable = true
				}
			}
		case sub == "push":
			if lower == "--receive-pack" || strings.HasPrefix(lower, "--receive-pack=") ||
				lower == "--exec" || strings.HasPrefix(lower, "--exec=") {
				out.dynamicExec = true
			}
		case sub == "grep":
			if lower == "--open-files-in-pager" || strings.HasPrefix(lower, "--open-files-in-pager=") {
				out.dynamicExec = true
			}
			if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsRune(arg[1:], 'O') {
				out.dynamicExec = true
			}
		}
	}
	return out
}

func isRiskyGitConfigEntry(entry string) bool {
	key, _, _ := strings.Cut(strings.TrimSpace(entry), "=")
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	switch lower {
	case "core.fsmonitor", "core.sshcommand", "core.pager", "core.editor",
		"core.hookspath", "core.askpass", "diff.external", "credential.helper",
		"sequence.editor", "uploadpack.packobjectshook", "gpg.program", "gpg.ssh.program":
		return true
	}
	if strings.HasPrefix(lower, "alias.") {
		return true
	}
	if strings.HasPrefix(lower, "filter.") && (strings.HasSuffix(lower, ".clean") || strings.HasSuffix(lower, ".smudge") || strings.HasSuffix(lower, ".process")) {
		return true
	}
	if strings.HasPrefix(lower, "difftool.") && strings.HasSuffix(lower, ".cmd") {
		return true
	}
	if strings.HasPrefix(lower, "mergetool.") && strings.HasSuffix(lower, ".cmd") {
		return true
	}
	return false
}
