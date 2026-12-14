package dataprofiles

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	maxSSHConfigIncludeDepth = 8
	maxSSHConfigFiles        = 64
	maxSSHConfigFileBytes    = 1 << 20
)

// SSHConfigHost describes a safe, non-wildcard Host alias discovered from ~/.ssh/config.
// Private key files and HostName targets are never read or returned.
type SSHConfigHost struct {
	Alias    string `json:"alias"`
	Port     int    `json:"port,omitempty"`
	Username string `json:"username,omitempty"`
}

// SetSSHDirForTest overrides the ~/.ssh directory scanned by DiscoverSSHConfigHosts.
func (s *Service) SetSSHDirForTest(dir string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.sshDir = strings.TrimSpace(dir)
	s.mu.Unlock()
}

// DiscoverSSHConfigHosts parses ~/.ssh/config (and safe nested Include files
// strictly within ~/.ssh/) and returns non-wildcard Host aliases.
func (s *Service) DiscoverSSHConfigHosts() ([]SSHConfigHost, error) {
	var sshDir string
	if s != nil {
		s.mu.RLock()
		sshDir = s.sshDir
		s.mu.RUnlock()
	}
	if sshDir == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return []SSHConfigHost{}, nil
		}
		sshDir = filepath.Join(home, ".ssh")
	}
	return DiscoverSSHConfigHostsInDir(sshDir)
}

// DiscoverSSHConfigHostsInDir reads <sshDir>/config and any Include files whose
// resolved real paths remain strictly inside sshDir. Missing config files return
// an empty slice without error.
func DiscoverSSHConfigHostsInDir(sshDir string) ([]SSHConfigHost, error) {
	trimmed := strings.TrimSpace(sshDir)
	if trimmed == "" {
		return []SSHConfigHost{}, nil
	}
	rootReal, err := filepath.EvalSymlinks(trimmed)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []SSHConfigHost{}, nil
		}
		return nil, err
	}
	rootReal = filepath.Clean(rootReal)
	rootInfo, err := os.Stat(rootReal)
	if err != nil || !rootInfo.IsDir() {
		return []SSHConfigHost{}, nil
	}

	mainConfig := filepath.Join(rootReal, "config")
	if _, err := os.Lstat(mainConfig); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []SSHConfigHost{}, nil
		}
		return nil, err
	}
	realMain, ok := resolveWithinSSHDir(rootReal, mainConfig)
	if !ok {
		return []SSHConfigHost{}, nil
	}

	homeDir := ""
	if filepath.Base(rootReal) == ".ssh" {
		homeDir = filepath.Dir(rootReal)
	} else if h, hErr := os.UserHomeDir(); hErr == nil {
		homeDir = h
	}

	p := &sshConfigParser{
		rootReal: rootReal,
		homeDir:  homeDir,
		visited:  make(map[string]bool),
		hosts:    make(map[string]*SSHConfigHost),
	}
	if err := p.parseFile(realMain, 0); err != nil {
		return nil, err
	}

	out := make([]SSHConfigHost, 0, len(p.order))
	for _, alias := range p.order {
		if item, exists := p.hosts[alias]; exists {
			out = append(out, *item)
		}
	}
	return out, nil
}

type sshConfigParser struct {
	rootReal  string
	homeDir   string
	visited   map[string]bool
	fileCount int
	order     []string
	hosts     map[string]*SSHConfigHost
}

func (p *sshConfigParser) parseFile(realPath string, depth int) error {
	if depth > maxSSHConfigIncludeDepth || p.fileCount >= maxSSHConfigFiles {
		return nil
	}
	if p.visited[realPath] {
		return nil
	}
	p.visited[realPath] = true
	p.fileCount++

	f, err := os.Open(realPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	var activeAliases []string
	scanner := bufio.NewScanner(io.LimitReader(f, maxSSHConfigFileBytes))
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for scanner.Scan() {
		key, args := parseSSHConfigDirective(scanner.Text())
		if key == "" || len(args) == 0 {
			continue
		}
		switch key {
		case "include":
			for _, pat := range args {
				for _, match := range p.expandIncludePattern(pat) {
					incReal, ok := resolveWithinSSHDir(p.rootReal, match)
					if !ok {
						continue
					}
					if err := p.parseFile(incReal, depth+1); err != nil {
						return err
					}
				}
			}
		case "match":
			activeAliases = nil
		case "host":
			activeAliases = activeAliases[:0]
			for _, rawAlias := range args {
				if !isValidSSHHostAlias(rawAlias) {
					continue
				}
				if _, exists := p.hosts[rawAlias]; !exists {
					p.hosts[rawAlias] = &SSHConfigHost{Alias: rawAlias}
					p.order = append(p.order, rawAlias)
				}
				activeAliases = append(activeAliases, rawAlias)
			}
		case "port":
			if len(activeAliases) == 0 {
				continue
			}
			portNum, convErr := strconv.Atoi(args[0])
			if convErr != nil || portNum < 1 || portNum > 65535 {
				continue
			}
			for _, alias := range activeAliases {
				if entry := p.hosts[alias]; entry != nil && entry.Port == 0 {
					entry.Port = portNum
				}
			}
		case "user":
			if len(activeAliases) == 0 {
				continue
			}
			user := strings.TrimSpace(args[0])
			if user == "" || strings.HasPrefix(user, "-") {
				continue
			}
			for _, alias := range activeAliases {
				if entry := p.hosts[alias]; entry != nil && entry.Username == "" {
					entry.Username = user
				}
			}
		}
	}
	return scanner.Err()
}

func (p *sshConfigParser) expandIncludePattern(raw string) []string {
	pat := strings.TrimSpace(raw)
	if pat == "" || strings.ContainsRune(pat, '\x00') {
		return nil
	}
	if strings.HasPrefix(pat, "~/") || strings.HasPrefix(pat, `~\`) {
		if p.homeDir == "" {
			return nil
		}
		pat = filepath.Join(p.homeDir, pat[2:])
	} else if !filepath.IsAbs(pat) {
		pat = filepath.Join(p.rootReal, pat)
	}
	matches, err := filepath.Glob(pat)
	if err != nil || len(matches) == 0 {
		return nil
	}
	sort.Strings(matches)
	return matches
}

func resolveWithinSSHDir(rootReal, candidate string) (string, bool) {
	realPath, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", false
	}
	realPath = filepath.Clean(realPath)
	rel, err := filepath.Rel(rootReal, realPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	info, err := os.Stat(realPath)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return realPath, true
}

func parseSSHConfigDirective(line string) (string, []string) {
	s := strings.TrimSpace(line)
	if s == "" || strings.HasPrefix(s, "#") {
		return "", nil
	}
	i := 0
	for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '=' {
		i++
	}
	key := strings.ToLower(s[:i])
	if key == "" {
		return "", nil
	}
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i < len(s) && s[i] == '=' {
		i++
	}
	var args []string
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) || s[i] == '#' {
			break
		}
		if s[i] == '"' {
			i++
			start := i
			for i < len(s) && s[i] != '"' {
				i++
			}
			args = append(args, s[start:i])
			if i < len(s) && s[i] == '"' {
				i++
			}
			continue
		}
		start := i
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		args = append(args, s[start:i])
	}
	return key, args
}

func isValidSSHHostAlias(alias string) bool {
	if alias == "" || len(alias) > 128 {
		return false
	}
	if strings.HasPrefix(alias, "-") {
		return false
	}
	if strings.ContainsAny(alias, "*?!") {
		return false
	}
	if strings.EqualFold(alias, "localhost") {
		return false
	}
	for i := 0; i < len(alias); i++ {
		c := alias[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func (s *Service) handleListSSHConfigHosts(w http.ResponseWriter, _ *http.Request) {
	hosts, err := s.DiscoverSSHConfigHosts()
	if err != nil {
		writeProfileJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeProfileJSON(w, http.StatusOK, map[string]any{"hosts": hosts})
}
