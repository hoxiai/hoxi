// Package hoxiconfig delegates repository-shared hoxi.json loading, validation,
// and overlay merging to github.com/hoxiai/hoxi-agent/hoxiconfig.
package hoxiconfig

import agentcfg "github.com/hoxiai/hoxi-agent/hoxiconfig"

const (
	FileName       = agentcfg.FileName
	MaxConfigBytes = agentcfg.MaxConfigBytes
)

var ErrInvalidConfig = agentcfg.ErrInvalidConfig

func Load(root string) (map[string]any, error) {
	return agentcfg.Load(root)
}

func SkillPaths(root string, doc map[string]any) []string {
	return agentcfg.SkillPaths(root, doc)
}

func SanitizeJSONC(raw []byte) ([]byte, error) {
	return agentcfg.SanitizeJSONC(raw)
}

func Overlay(base, project map[string]any) map[string]any {
	return agentcfg.Overlay(base, project)
}

func ToolAction(doc map[string]any, name string) string {
	return agentcfg.ToolAction(doc, name)
}

func PermissionNames() map[string]bool {
	return agentcfg.PermissionNames()
}
