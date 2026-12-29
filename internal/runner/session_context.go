package runner

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/hoxiai/hoxi/internal/llm"
)

// Keep callbacks on their owning Service. A resolver can capture its gateway
// (and thus the Service); a global resolver table would keep that cycle alive.
// Snapshot under mu, then call into extensions without holding a runner lock.
type sessionHooks struct {
	mu          sync.RWMutex
	policy      SessionContextPolicy
	bundle      SessionBundleResolver
	mcp         SessionMCPResolver
	browserMCP  BrowserMCPProvider
	computerMCP ComputerMCPProvider
	workflowMCP WorkflowMCPProvider
	mediaMCP    MediaMCPProvider
}

// SessionContextPolicy supplies optional context without receiving the user's
// message, caller system or history. HasContext is used before OpenCode adoption.
// IsolateRuntime identifies modes that must not mount session bundles or MCP.
type SessionContextPolicy struct {
	HasContext     func(sessionID string) bool
	IsolateRuntime func(mode string) bool
	Sections       []SessionContextSection
}

// SessionContextSection resolves one complete, credential-free block. Tag is
// its optional bare element name. Suppress also removes previously injected
// copies from a caller or ledger, even if the original binding is gone.
type SessionContextSection struct {
	Tag      string
	Suppress func(mode, agentPrompt string) bool
	Resolve  func(sessionID, directory string) string
	// Optional trusted instructions for the native coding preset. Never take
	// these from the caller, the rendered section, or a stored transcript.
	NativeWorkflowGuidance string
}

type sessionPrompt struct {
	text, workflowGuidance string
}

func (s *Service) SetSessionContextPolicy(policy SessionContextPolicy) {
	if s == nil {
		return
	}
	policy.Sections = slices.Clone(policy.Sections)
	s.sessionHooks.mu.Lock()
	s.sessionHooks.policy = policy
	s.sessionHooks.mu.Unlock()
}

func (s *Service) sessionContextPolicy() SessionContextPolicy {
	if s == nil {
		return SessionContextPolicy{}
	}
	s.sessionHooks.mu.RLock()
	defer s.sessionHooks.mu.RUnlock()
	return s.sessionHooks.policy
}

// SetSessionContextResolver is the shorthand for a mode-independent policy.
func (s *Service) SetSessionContextResolver(fn func(sessionID, directory string) string) {
	var policy SessionContextPolicy
	if fn != nil {
		policy.Sections = []SessionContextSection{{Resolve: fn}}
	}
	s.SetSessionContextPolicy(policy)
}

func (s *Service) hasSessionContext(sessionID, directory string) bool {
	if strings.TrimSpace(sessionID) == "" {
		return false
	}
	policy := s.sessionContextPolicy()
	if policy.HasContext != nil {
		return policy.HasContext(sessionID)
	}
	for _, section := range policy.Sections {
		if section.Resolve != nil && strings.TrimSpace(section.Resolve(sessionID, directory)) != "" {
			return true
		}
	}
	return false
}

// IsSessionRuntimeIsolated follows delegated sessions, not ordinary forks.
func (s *Service) IsSessionRuntimeIsolated(sessionID string) bool {
	return s.isRuntimeIsolated(sessionID, s.sessionContextPolicy())
}

type isolatedSkillSessionKey struct{}

// IsSkillContextIsolated also respects a pending mode switch. Explicit skills
// are verified before admission, when the store still holds the previous mode.
// This request-local restriction may narrow, never widen, the stored policy.
func (s *Service) IsSkillContextIsolated(ctx context.Context, sessionID string) bool {
	return ctx.Value(isolatedSkillSessionKey{}) == sessionID || s.IsSessionRuntimeIsolated(sessionID)
}

func (s *Service) resolveTurnSkill(ctx context.Context, rec SessionRecord, mode string, sel *SkillSelection) (ResolvedSkill, error) {
	if sel == nil {
		return ResolvedSkill{}, nil
	}
	if isolate := s.sessionContextPolicy().IsolateRuntime; isolate != nil && isolate(mode) {
		ctx = context.WithValue(ctx, isolatedSkillSessionKey{}, rec.ID)
	}
	return s.resolveSkillSelection(ctx, rec.WorktreePath, rec.ID, rec.Runtime, *sel)
}

func (s *Service) isRuntimeIsolated(sessionID string, policy SessionContextPolicy) bool {
	if s == nil || s.store == nil || policy.IsolateRuntime == nil {
		return false
	}
	cur := strings.TrimSpace(sessionID)
	for depth := 0; cur != "" && depth < 8; depth++ {
		rec, ok := s.lookupSessionMeta(cur)
		if !ok {
			return depth > 0 // A detached child cannot establish its owner's mode.
		}
		if policy.IsolateRuntime(rec.Mode) {
			return true
		}
		if !rec.Subagent {
			return false
		}
		cur = strings.TrimSpace(rec.ParentID)
	}
	return strings.TrimSpace(sessionID) != "" // Broken, cyclic or over-depth delegation.
}

// sessionCallerSystem merges once, after slash-command mode selection and
// before runtime-specific agent injection. Treat the extension's sections as
// one snapshot: never mix a caller/ledger binding with a different live one.
func (p SessionContextPolicy) sessionCallerSystem(rec SessionRecord, mode, agentPrompt, caller string) sessionPrompt {
	if len(p.Sections) == 0 || strings.TrimSpace(rec.ID) == "" {
		return sessionPrompt{text: caller}
	}
	var active []SessionContextSection
	for _, section := range p.Sections {
		if section.Suppress != nil && section.Suppress(mode, agentPrompt) {
			if tag := section.Tag; tag != "" {
				caller = stripTaggedPromptSection(caller, "<"+tag+">", "</"+tag+">")
			}
			continue
		}
		active = append(active, section)
	}
	var result sessionPrompt
	result.text = caller
	present := false
	for _, section := range active {
		if tag := section.Tag; tag != "" && strings.Contains(caller, "<"+tag+">") {
			present = true
			if strings.Contains(caller, "</"+tag+">") {
				result.workflowGuidance = joinPromptSections(result.workflowGuidance, section.NativeWorkflowGuidance)
			}
		}
	}
	if present {
		return result
	}
	var blocks []string
	for _, section := range active {
		if section.Resolve == nil {
			continue
		}
		block := strings.TrimSpace(section.Resolve(rec.ID, rec.WorktreePath))
		if block == "" {
			continue
		}
		result.workflowGuidance = joinPromptSections(result.workflowGuidance, section.NativeWorkflowGuidance)
		if !strings.Contains(caller, block) {
			blocks = append(blocks, block)
		}
	}
	result.text = joinPromptSections(strings.Join(blocks, "\n\n"), caller)
	return result
}

// Recovery and live OpenCode steering have an effective mode but do not
// expand slash commands or inject the agent's own prompt again.
func (s *Service) restoredCallerSystem(rec SessionRecord, mode, caller string) sessionPrompt {
	policy := s.sessionContextPolicy()
	var prompt string
	for _, section := range policy.Sections {
		if section.Suppress != nil {
			_, agents := llm.LoadAgents(rec.WorktreePath, nil)
			prompt = agents[strings.ToLower(strings.TrimSpace(mode))].Prompt
			break
		}
	}
	return policy.sessionCallerSystem(rec, mode, prompt, strings.TrimSpace(caller))
}
