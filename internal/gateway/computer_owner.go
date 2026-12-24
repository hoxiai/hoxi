package gateway

import (
	"path/filepath"
	"strings"
	"unicode"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

// Desktop-only labels. Never attach these to the agent's status response,
// use them as authorization keys, or read a transcript to derive them.
type computerOwner struct {
	ProjectID    string `json:"projectID,omitempty"`
	ProjectName  string `json:"projectName"`
	SessionTitle string `json:"sessionTitle,omitempty"`
}

// Mutable names must not insert new fields or override text direction in the
// native consent dialog.
func computerLabel(raw string) string {
	var b strings.Builder
	n := 0
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			r = ' '
		}
		if n == 120 {
			b.WriteRune('…')
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

func (g *Gateway) computerOwnerFor(scope computer.Scope) computerOwner {
	dir := scope.Directory
	var owner computerOwner
	if g.runner != nil && g.runner.Store() != nil {
		if rec, ok := g.runner.Store().Meta(scope.SessionID); ok {
			bound := firstNonEmptyGateway(rec.WorktreePath, rec.ProjectDir)
			if sameCanonPath(bound, dir) || sameDirectory(bound, dir) {
				owner.ProjectID = rec.ProjectID
				owner.SessionTitle = computerLabel(rec.Title)
				dir = firstNonEmptyGateway(rec.ProjectDir, dir)
			}
		}
	}
	if root := hoxipaths.ProjectRootForWorktree(dir); root != "" {
		dir = root
	}
	if project, ok := g.workspaces.LookupProject(owner.ProjectID, dir); ok {
		owner.ProjectID = project.ID
		owner.ProjectName = computerLabel(project.Name)
	}
	if owner.ProjectName == "" && dir != "" {
		owner.ProjectName = computerLabel(filepath.Base(dir))
	}
	return owner
}

type computerUIGrant struct {
	computer.Grant
	computerOwner
	ControlID string `json:"controlID"`
	Primary   bool   `json:"primary,omitempty"`
}

func (g *Gateway) computerGrantForUI(grant *computer.Grant) *computerUIGrant {
	if grant == nil {
		return nil
	}
	return &computerUIGrant{Grant: *grant, ControlID: grant.ControlID, computerOwner: g.computerOwnerFor(grant.Scope)}
}

func (g *Gateway) computerGrantsForUI(grants []computer.Grant) []computerUIGrant {
	primary, _ := selectPrimaryComputerGrant(grants)
	list := make([]computerUIGrant, len(grants))
	for i := range grants {
		list[i] = *g.computerGrantForUI(&grants[i])
		list[i].Primary = grants[i].Scope == primary.Scope
	}
	return list
}
