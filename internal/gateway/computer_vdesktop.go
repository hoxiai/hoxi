package gateway

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/computer"
)

func (g *Gateway) handleComputerVirtualDesktop(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var scope computer.Scope
		if r.URL.Query().Get("sessionID") != "" && r.URL.Query().Get("directory") != "" {
			if sc, err := g.computerScope(r); err == nil {
				scope = sc
			}
		}
		image := strings.TrimSpace(r.URL.Query().Get("image"))
		info := g.computer.VirtualDesktopStatus(r.Context(), scope, image)
		writeJSON(w, http.StatusOK, map[string]any{"virtualDesktop": info})
	case http.MethodPost:
		var req struct {
			Action            string   `json:"action"`
			Image             string   `json:"image,omitempty"`
			BaseImage         string   `json:"baseImage,omitempty"`
			Width             int      `json:"width,omitempty"`
			Height            int      `json:"height,omitempty"`
			MountWorkspace    bool     `json:"mountWorkspace,omitempty"`
			WorkspaceReadOnly bool     `json:"workspaceReadOnly,omitempty"`
			AllowNetwork      bool     `json:"allowNetwork,omitempty"`
			AutoApprove       *bool    `json:"autoApprove,omitempty"`
			Argv              []string `json:"argv,omitempty"`
		}
		if err := decodeComputerJSON(w, r, &req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_virtual_desktop_request")
			return
		}
		switch strings.TrimSpace(req.Action) {
		case "build-image":
			buildCtx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
			defer cancel()
			img, err := g.computer.BuildVirtualDesktopImage(buildCtx, req.Image, req.BaseImage)
			if err != nil {
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			}
			info := g.computer.VirtualDesktopStatus(r.Context(), computer.Scope{}, img)
			writeJSON(w, http.StatusOK, map[string]any{"image": img, "virtualDesktop": info})
		case "start":
			scope, err := g.computerScope(r)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			autoApprove := true
			if req.AutoApprove != nil {
				autoApprove = *req.AutoApprove
			}
			startCtx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
			defer cancel()
			grant, info, err := g.computer.StartVirtualDesktop(startCtx, scope, computer.VirtualDesktopOptions{
				Image:             req.Image,
				Width:             req.Width,
				Height:            req.Height,
				MountWorkspace:    req.MountWorkspace,
				WorkspaceReadOnly: req.WorkspaceReadOnly,
				AllowNetwork:      req.AllowNetwork,
				AutoApprove:       autoApprove,
			})
			if err != nil {
				status := http.StatusConflict
				if err.Error() == "invalid_virtual_desktop_image" || err.Error() == "invalid_virtual_desktop_resolution" {
					status = http.StatusBadRequest
				}
				writeJSONError(w, status, err.Error())
				return
			}
			if g.runner != nil {
				g.runner.CancelComputerApprovals(scope.SessionID)
			}
			writeJSON(w, http.StatusOK, map[string]any{"grant": g.computerGrantForUI(grant), "virtualDesktop": info})
		case "stop":
			scope, err := g.computerScope(r)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if cur := g.computer.Current(scope); cur != nil && cur.VirtualDesktop {
				g.computer.Revoke(scope)
				if g.runner != nil {
					g.runner.CancelComputerApprovals(scope.SessionID)
				}
			}
			info := g.computer.VirtualDesktopStatus(r.Context(), scope, req.Image)
			writeJSON(w, http.StatusOK, map[string]any{"grant": g.computerGrantForUI(g.computer.Current(scope)), "virtualDesktop": info})
		case "launch-app":
			scope, err := g.computerScope(r)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			launchCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			pid, err := g.computer.LaunchVirtualDesktopApp(launchCtx, scope, req.Argv)
			if err != nil {
				status := http.StatusConflict
				if err.Error() == "invalid_command" {
					status = http.StatusBadRequest
				}
				writeJSONError(w, status, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"pid": pid})
		default:
			writeJSONError(w, http.StatusBadRequest, "invalid_virtual_desktop_action")
		}
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET_or_POST_required")
	}
}
