package runner

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/hoxiai/hoxi/internal/hoxiconfig"
)

type audioJob struct {
	sid    string
	cancel context.CancelFunc
}

func (g *approvalGate) cancelAudioLocked(sid string) {
	for job := range g.audioJobs {
		if g.desktopClosed || job.sid == sid {
			job.cancel()
			delete(g.audioJobs, job)
		}
	}
}

// BindAudioSession includes the post-approval transfer in the session's stop,
// deletion and shutdown boundaries, even for a separate loopback HTTP client.
func (s *Service) BindAudioSession(ctx context.Context, sid string) (context.Context, func(), error) {
	if s == nil || s.gate == nil || sid == "" {
		return nil, nil, errors.New("no audio session")
	}
	g := s.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.desktopClosed || g.deletingSessions[sid] > 0 {
		return nil, nil, errors.New("audio session closing")
	}
	ctx, cancel := context.WithCancel(ctx)
	job := &audioJob{sid, cancel}
	if g.audioJobs == nil {
		g.audioJobs = make(map[*audioJob]struct{})
	}
	g.audioJobs[job] = struct{}{}
	return ctx, func() {
		cancel()
		g.mu.Lock()
		delete(g.audioJobs, job)
		g.mu.Unlock()
	}, nil
}

// CheckAudioSession is not an approval. It also runs after the model call so
// stale/deleted sessions cannot publish into a different worktree.
func (s *Service) CheckAudioSession(sessionID, dir, tool, output string, cloud bool) error {
	if s == nil || sessionID == "" || dir == "" || s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		return errors.New("generated audio requires an active desktop session")
	}
	sid, err := s.ResolveBrowserSession(sessionID, dir)
	if err != nil || sid == "" {
		return errors.New("invalid audio session directory")
	}
	rec, ok := s.effectiveSessionRecord(sid)
	if !ok || rec.ArchivedAt > 0 || isReadOnlyMode(rec.Mode) || isReadOnlyMode(rec.Agent) {
		return errors.New("inactive audio session")
	}
	if reason, denied := sessionDeniedToolReason(rec, tool, map[string]any{"outputPath": output}); denied {
		return errors.New(reason)
	}
	project, err := hoxiconfig.Load(dir)
	if err != nil {
		return err
	}
	if hoxiconfig.ToolAction(project, tool) == "deny" {
		return errors.New("audio generation denied by project policy")
	}
	if cloud {
		if _, denied := sessionDeniedToolReason(rec, "hoxi_tools", map[string]any{"action": "run"}); denied || hoxiconfig.ToolAction(project, "hoxi_tools") == "deny" {
			return errors.New("cloud execution denied by session or project policy")
		}
	}
	if output != "" {
		if !filepath.IsLocal(output) {
			return errors.New("expected a workspace-relative audio output path")
		}
		if reason, denied := sessionWriteTargetViolation(rec, dir, filepath.Join(dir, output)); denied {
			return errors.New(reason)
		}
	}
	return nil
}
