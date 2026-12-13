package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/runner"
)

const (
	workAppRegistryPath        = "/api/hoxi/work/apps-summary"
	workAppOverviewPath        = "/api/hoxi/work/apps-overview"
	workPackageSessionsPrefix  = "/api/hoxi/work/app-sessions/"
	workPackageSessionsPattern = "/api/hoxi/work/app-sessions/*"

	maxWorkPackageSessionBodyBytes = 8 << 10
)

// WorkAppRegistryEntry is the strict v1 mobile directory wire contract. Never
// marshal an extension's manifest, connection state, or installation metadata here.
type WorkAppRegistryEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// WorkAppLaunchpadEntry is a sanitized static quick-start prompt item from an
// installed extension package's launchpad slot. Never carries file paths,
// local service commands, permissions, or store credentials.
type WorkAppLaunchpadEntry struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Prompt      string `json:"prompt"`
	Skill       string `json:"skill,omitempty"`
}

// WorkAppOverviewEntry is the enriched mobile directory wire contract combining
// sanitized installed metadata with live session/attention counts.
type WorkAppOverviewEntry struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	Status               string `json:"status"`
	Description          string `json:"description,omitempty"`
	SessionCount         int    `json:"sessionCount"`
	RunningCount         int    `json:"runningCount"`
	PendingApprovalCount int    `json:"pendingApprovalCount"`
}

// WorkAppRemoteMetadata exposes display fields only, not the account or workspace scope.
type WorkAppRemoteMetadata struct {
	ID                 string                  `json:"id"`
	Name               string                  `json:"name"`
	Description        string                  `json:"description,omitempty"`
	Launchpad          []WorkAppLaunchpadEntry `json:"launchpad,omitempty"`
	CanCreateSession   bool                    `json:"canCreateSession"`
	HasAccountBinding  bool                    `json:"hasAccountBinding,omitempty"`
	ActiveAccountLabel string                  `json:"activeAccountLabel,omitempty"`
}

// RemoteAppSessions is the paired controller's read-only session snapshot.
type RemoteAppSessions struct {
	Items            []runner.SessionInfo   `json:"items"`
	Statuses         map[string]string      `json:"statuses"`
	PendingApprovals map[string]int         `json:"pendingApprovals"`
	App              *WorkAppRemoteMetadata `json:"app,omitempty"`
}

// RemoteAppSessionRequest deliberately excludes directory, store, tools, and sandbox.
type RemoteAppSessionRequest struct {
	Title           string `json:"title,omitempty"`
	Runtime         string `json:"runtime,omitempty"`
	ProviderID      string `json:"providerID,omitempty"`
	ModelID         string `json:"modelID,omitempty"`
	ClientRequestID string `json:"clientRequestId,omitempty"`
}

// RemoteAppExtension supplies data for the four existing paired routes. The
// gateway owns admission, parsing and serialization. This interface passes no
// raw requests, headers or response writers to the extension.
type RemoteAppExtension interface {
	ListWorkAppRegistryEntries() ([]WorkAppRegistryEntry, error)
	ListRemoteAppOverview() ([]WorkAppOverviewEntry, error)
	ListRemoteAppSessions(appID string) (RemoteAppSessions, int)
	CreateRemoteAppSession(context.Context, string, RemoteAppSessionRequest) (runner.SessionInfo, int)
}

func (g *Gateway) handleRemoteApps(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !isRemoteRequest(r) || !tunnelRequestAllowed(r) {
		writeJSONError(w, http.StatusForbidden, "paired controller and supported route required")
		return
	}
	var appID string
	switch r.URL.Path {
	case workAppRegistryPath, workAppOverviewPath:
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusForbidden, "only a directory read is supported")
			return
		}
	default:
		if (r.Method != http.MethodGet && r.Method != http.MethodPost) || !tunnelPatternMatch(workPackageSessionsPattern, r.URL.Path) {
			writeJSONError(w, http.StatusForbidden, "invalid work app sessions route")
			return
		}
		var err error
		appID, err = hoxipaths.ValidateWorkAppID(strings.TrimPrefix(r.URL.Path, workPackageSessionsPrefix))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid work app id")
			return
		}
	}
	for _, ext := range g.extensions {
		if source, ok := ext.(RemoteAppExtension); ok {
			serveRemoteApp(w, r, source, appID)
			return
		}
	}
	writeJSONError(w, http.StatusNotImplemented, "work apps not supported")
}

func serveRemoteApp(w http.ResponseWriter, r *http.Request, source RemoteAppExtension, appID string) {
	switch r.URL.Path {
	case workAppRegistryPath:
		items, err := source.ListWorkAppRegistryEntries()
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "work directory unavailable")
			return
		}
		if items == nil {
			items = []WorkAppRegistryEntry{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case workAppOverviewPath:
		items, err := source.ListRemoteAppOverview()
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "work directory unavailable")
			return
		}
		if items == nil {
			items = []WorkAppOverviewEntry{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	default:
		if r.Method == http.MethodGet {
			result, status := source.ListRemoteAppSessions(appID)
			if status != http.StatusOK {
				writeRemoteAppFailure(w, status)
				return
			}
			writeJSON(w, status, result)
			return
		}
		body, ok := readRemoteAppSessionRequest(w, r)
		if !ok {
			return
		}
		info, status := source.CreateRemoteAppSession(r.Context(), appID, body)
		if status != http.StatusOK || info.ID == "" {
			writeRemoteAppFailure(w, status)
			return
		}
		writeJSON(w, status, info)
	}
}

func writeRemoteAppFailure(w http.ResponseWriter, status int) {
	switch status {
	case http.StatusNotFound:
		writeJSONError(w, status, "work app not installed")
	case http.StatusConflict:
		writeJSONError(w, status, "conflicting app session request")
	case http.StatusRequestTimeout, http.StatusForbidden, http.StatusBadRequest:
		writeJSONError(w, status, http.StatusText(status))
	default:
		writeJSONError(w, http.StatusServiceUnavailable, "work app sessions unavailable")
	}
}

func readRemoteAppSessionRequest(w http.ResponseWriter, r *http.Request) (RemoteAppSessionRequest, bool) {
	var body RemoteAppSessionRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxWorkPackageSessionBodyBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read request body")
		return body, false
	}
	if len(raw) > maxWorkPackageSessionBodyBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return body, false
	}
	if raw = bytes.TrimSpace(raw); len(raw) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if raw[0] != '{' || dec.Decode(&body) != nil || dec.Decode(&json.RawMessage{}) != io.EOF {
			writeJSONError(w, http.StatusBadRequest, "invalid work app session request")
			return body, false
		}
	}
	body.ClientRequestID = strings.TrimSpace(body.ClientRequestID)
	if len(r.Header.Values("X-Idempotency-Key")) > 1 {
		writeJSONError(w, http.StatusBadRequest, "ambiguous idempotency key")
		return body, false
	}
	if id := strings.TrimSpace(r.Header.Get("X-Idempotency-Key")); id != "" {
		if len(id) > maxWorkPackageSessionBodyBytes || (body.ClientRequestID != "" && id != body.ClientRequestID) {
			writeJSONError(w, http.StatusBadRequest, "invalid idempotency key")
			return body, false
		}
		body.ClientRequestID = id
	}
	return body, true
}
