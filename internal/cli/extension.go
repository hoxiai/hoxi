package cli

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"strings"
	"sync"
)

// SubcommandContext carries runtime streams and gateway bootstrap context for
// registered CLI subcommands.
type SubcommandContext struct {
	Args              []string
	Cwd               string
	DefaultBridgeAddr string
	BootHeadless      HeadlessBootFunc
	Stdin             io.Reader
	Stdout            io.Writer
	Stderr            io.Writer
}

// SubcommandHandler executes an extension CLI subcommand and returns an exit code.
type SubcommandHandler func(ctx context.Context, sc SubcommandContext) int

type registeredSubcommand struct {
	name     string
	helpLine string
	handler  SubcommandHandler
}

var (
	subcmdMu    sync.RWMutex
	subcmdOrder []string
	subcmdMap   = make(map[string]registeredSubcommand)
)

// RegisterSubcommand registers an optional CLI subcommand (e.g. from a local extension).
func RegisterSubcommand(name, helpLine string, handler SubcommandHandler) {
	key := strings.TrimSpace(name)
	// Shell policy trusts doc inspect/read. Never replace their dispatcher.
	if key == "" || key == "doc" || handler == nil {
		return
	}
	subcmdMu.Lock()
	if _, exists := subcmdMap[key]; !exists {
		subcmdOrder = append(subcmdOrder, key)
	}
	subcmdMap[key] = registeredSubcommand{
		name:     key,
		helpLine: helpLine,
		handler:  handler,
	}
	subcmdMu.Unlock()
}

func isRegisteredSubcommand(name string) bool {
	subcmdMu.RLock()
	_, ok := subcmdMap[strings.TrimSpace(name)]
	subcmdMu.RUnlock()
	return ok
}

func lookupRegisteredSubcommand(name string) (SubcommandHandler, bool) {
	subcmdMu.RLock()
	entry, ok := subcmdMap[strings.TrimSpace(name)]
	subcmdMu.RUnlock()
	if !ok {
		return nil, false
	}
	return entry.handler, true
}

func registeredHelpLines() []string {
	subcmdMu.RLock()
	defer subcmdMu.RUnlock()
	var lines []string
	for _, key := range subcmdOrder {
		if line := strings.TrimRight(subcmdMap[key].helpLine, "\n"); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// DocAction receives a validated target and the remaining positional arguments.
// Additional input/output paths must go through ResolveSafeDocPath as well.
type DocAction func(targetPath string, sc SubcommandContext) int

type docActionRegistration struct {
	usage string
	bind  func(*flag.FlagSet) DocAction
}

var docActions = make(map[string]docActionRegistration)

// RegisterDocAction extends hoxi doc without shadowing the read-only built-ins.
// The binder creates fresh flag storage for each invocation.
func RegisterDocAction(name, usage string, bind func(*flag.FlagSet) DocAction) {
	key := strings.ToLower(strings.TrimSpace(name))
	switch key {
	case "", "inspect", "read", "extract", "help":
		return
	}
	if bind == nil || strings.HasPrefix(key, "-") || strings.ContainsAny(key, " \t\n\r") {
		return
	}
	subcmdMu.Lock()
	defer subcmdMu.Unlock()
	docActions[key] = docActionRegistration{usage: usage, bind: bind}
}

// ResolveSafeDocPath validates and resolves a document/spreadsheet path against
// credential and protected path guards.
func ResolveSafeDocPath(rawPath, cwd string) (string, error) {
	return resolveSafeDocPath(rawPath, cwd)
}

// WriteJSON encodes v as indented JSON to w.
func WriteJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
