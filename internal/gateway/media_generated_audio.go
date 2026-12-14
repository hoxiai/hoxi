package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/llm"
	"github.com/hoxiai/hoxi/internal/provider"
	"github.com/hoxiai/hoxi/internal/runner"
)

// BindAudioGenerator is a startup-only hook. Without an adapter the routes
// remain reserved, the SDK schemas are absent and no catalog is consulted.
func (g *Gateway) BindAudioGenerator(adapter llm.AudioGenerator) {
	if g.audioGenerator == nil {
		g.audioGenerator = adapter
	}
}

type generatedAudioRequest struct {
	llm.AudioPrompt
	ProviderID string `json:"providerID,omitempty"`
	ModelID    string `json:"modelID,omitempty"`
	OutputPath string `json:"outputPath,omitempty"`
	Cloud      bool   `json:"cloud,omitempty"`
}

func (g *Gateway) supportedAudioModels(kind llm.ModelSlot, models []llm.SlotModelOption) []llm.SlotModelOption {
	return slices.DeleteFunc(models, func(m llm.SlotModelOption) bool {
		return !g.audioGenerator.Supports(kind, m.ModelID)
	})
}

func (g *Gateway) cloudAudioModels() map[llm.ModelSlot][]llm.SlotModelOption {
	if g.audioGenerator == nil || !g.cloudToolsAvailable() {
		return nil
	}
	return map[llm.ModelSlot][]llm.SlotModelOption{
		llm.ModelSlotMusic: g.audioGenerator.CloudModels(llm.ModelSlotMusic),
		llm.ModelSlotSound: g.audioGenerator.CloudModels(llm.ModelSlotSound),
	}
}

type audioPlan struct {
	pid, mid, resolution string
	op                   llm.AudioOperation
}

func (g *Gateway) selectAudio(kind llm.ModelSlot, req generatedAudioRequest) (audioPlan, error) {
	var candidates []llm.SlotModelOption
	pid, mid := req.ProviderID, req.ModelID
	resolution := "explicit"
	if req.Cloud {
		candidates = g.cloudAudioModels()[kind]
		resolution = "cloud"
	} else if g.providers != nil {
		candidates = g.supportedAudioModels(kind, g.providers.ListModelsBySlot(kind))
		if pid == "" && mid == "" {
			prefs := g.providers.LoadMediaRolePrefs()
			pin := prefs.MusicModel
			if kind == llm.ModelSlotSound {
				pin = prefs.SoundModel
			}
			resolution = "configured_model"
			if pin != "" {
				pid, mid, _ = strings.Cut(pin, "/")
				resolution = "role_default"
			}
		}
	}
	var invalid error
	for _, m := range candidates {
		if (pid != "" && pid != m.ProviderID) || (mid != "" && mid != m.ModelID) {
			continue
		}
		op, err := g.audioGenerator.Build(kind, m.ModelID, req.AudioPrompt)
		if err != nil {
			invalid = err
			continue // parameter compatibility only; never retry a submitted job
		}
		return audioPlan{m.ProviderID, m.ModelID, resolution, op}, nil
	}
	if invalid != nil {
		return audioPlan{}, invalid
	}
	return audioPlan{}, llm.ErrUnavailable
}

func (g *Gateway) generatedAudioRoute(kind llm.ModelSlot) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isRemoteRequest(r) || isAppMediaRequest(r) {
			writeJSONError(w, http.StatusForbidden, "desktop audio generation only")
			return
		}
		if g.audioGenerator == nil {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid audio request")
			return
		}
		q := r.URL.Query()
		res, err := g.generateAudio(r.Context(), kind, raw, q.Get("sessionID"), q.Get("directory"))
		if err != nil {
			if errors.Is(err, llm.ErrUnavailable) {
				g.writeMissingMediaModel(w, string(kind), "no matching "+string(kind)+" generation model configured")
				return
			}
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	}
}

func (g *Gateway) invokeGeneratedAudio(ctx context.Context, tc agent.ToolContext, name string, raw json.RawMessage) (agent.HostToolResult, error) {
	result := agent.HostToolResult{Title: name}
	if g.audioGenerator == nil || !tc.PermissionVetted || tc.SessionID == "" || tc.WorktreeDir == "" || strings.EqualFold(tc.Mode, "plan") {
		return result, errors.New("audio generation requires a managed build session and permission check")
	}
	kind := llm.ModelSlot(strings.TrimPrefix(name, "hoxi_"))
	res, err := g.generateAudio(ctx, kind, raw, tc.SessionID, tc.WorktreeDir)
	if errors.Is(err, llm.ErrUnavailable) {
		result.Metadata = map[string]any{"missingCapability": string(kind)}
		if g.cloudToolsAvailable() {
			result.Metadata["cloudAvailable"] = true
		}
		return result, fmt.Errorf("no matching %s generation model configured; do not substitute speech", kind)
	}
	if err != nil {
		return result, err
	}
	result.Metadata = res
	compact, _ := json.Marshal(res)
	result.Output = string(compact)
	return result, nil
}

func (g *Gateway) generateAudio(ctx context.Context, kind llm.ModelSlot, raw []byte, sessionID, dir string) (map[string]any, error) {
	var req generatedAudioRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 64<<10 || dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("expected a non-empty audio prompt and valid options")
	}
	if !filepath.IsAbs(dir) || (req.Cloud && (sessionID == "" || !g.cloudToolsAvailable())) {
		return nil, errors.New("absolute workspace required; cloud audio requires an online desktop session")
	}
	if req.OutputPath == "" && sessionID == "" {
		req.OutputPath = fmt.Sprintf("generated_%s_%d.mp3", kind, time.Now().UnixNano())
	}
	if sessionID != "" {
		if g.runner == nil || g.runner.Attachments() == nil {
			return nil, errors.New("audio session unavailable")
		}
		sid, err := g.runner.ResolveBrowserSession(sessionID, dir)
		if err != nil || sid == "" {
			return nil, errors.New("invalid audio workspace")
		}
		sessionID = sid
		var release func()
		ctx, release, err = g.runner.BindAudioSession(ctx, sid)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	tool := "hoxi_" + string(kind)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	original, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if cur, err := os.Stat(dir); err != nil || !os.SameFile(original, cur) {
			return errors.New("audio workspace changed")
		}
		if sessionID != "" {
			if err := g.runner.CheckAudioSession(sessionID, dir, tool, req.OutputPath, req.Cloud); err != nil {
				return err
			}
		}
		if req.Cloud && !g.cloudToolsAvailable() {
			return errors.New("cloud tools unavailable")
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	if req.OutputPath != "" {
		if err := checkAudioDestination(root, dir, req.OutputPath); err != nil {
			return nil, err
		}
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(filepath.Join(realDir, req.OutputPath))
		if _, busy := g.audioWrites.LoadOrStore(key, struct{}{}); busy {
			return nil, errors.New("audio output already reserved by another generation")
		}
		defer g.audioWrites.Delete(key)
	}
	plan, err := g.selectAudio(kind, req)
	if err != nil {
		return nil, err
	}
	var quote llm.AudioQuote
	var post func(context.Context) ([]byte, error)
	var host string
	if req.Cloud {
		quote, err = g.audioGenerator.Quote(ctx, plan.op)
	} else {
		host, post, err = g.providers.PrepareAudioPost(plan.pid, plan.mid, plan.op)
	}
	if err != nil {
		return nil, err
	}
	if sessionID != "" {
		req.ProviderID, req.ModelID = plan.pid, plan.mid
		label := plan.pid + "/" + plan.mid + " @ " + host
		if req.Cloud {
			if quote.EstimatedPoints <= 0 || quote.Run == nil {
				return nil, errors.New("cloud audio estimate required")
			}
			label = fmt.Sprintf("%s/%s · ~%d points (estimate)", plan.pid, plan.mid, quote.EstimatedPoints)
		}
		args, _ := json.MarshalIndent(struct {
			generatedAudioRequest
			EstimatedPoints int    `json:"estimatedPoints,omitempty"`
			Host            string `json:"host,omitempty"`
		}{req, quote.EstimatedPoints, host}, "", "  ")
		if err := g.runner.RequestDesktopApproval(ctx, sessionID, dir, runner.DesktopApproval{
			Permission: tool, Pattern: label, Description: label, Arguments: string(args),
		}); err != nil {
			return nil, err
		}
	}
	if err := check(); err != nil {
		return nil, err
	}
	if err := checkAudioDestination(root, dir, req.OutputPath); err != nil {
		return nil, err
	}
	var output llm.AudioOutput
	if req.Cloud {
		output, err = quote.Run(ctx)
	} else {
		var data []byte
		if data, err = post(ctx); err == nil {
			output, err = g.audioGenerator.Decode(data)
		}
	}
	if err != nil {
		return nil, err
	}
	if output.URL != "" {
		if err := check(); err != nil {
			return nil, err
		}
		output.Data, err = provider.DownloadGeneratedAudio(ctx, output.URL)
		if err != nil {
			return nil, err
		}
	}
	if err := check(); err != nil {
		return nil, err
	}
	if !validGeneratedMP3(output.Data) {
		return nil, errors.New("provider did not return a valid MP3 (32 MiB maximum); do not retry automatically")
	}
	item := mediaImageSavedItem{Mime: "audio/mpeg", Path: req.OutputPath, Filename: filepath.Base(req.OutputPath)}
	if sessionID != "" {
		if item.Path == "" {
			item.Filename = fmt.Sprintf("generated_%s_%d.mp3", kind, time.Now().UnixNano())
		}
		store := g.runner.Attachments()
		if store == nil {
			return nil, errors.New("audio attachment store unavailable")
		}
		meta, err := store.Save(attachment.SaveRequest{Directory: dir, SessionID: sessionID, Filename: item.Filename, Mime: item.Mime, Data: output.Data, MaxBytes: llm.MaxGeneratedAudioBytes})
		if err != nil {
			return nil, err
		}
		item.URL = meta.URL
		if err := check(); err != nil {
			_ = store.Delete(meta.ID)
			return nil, err
		}
	}
	res := map[string]any{"ok": true, "providerID": plan.pid, "modelID": plan.mid, "resolution": plan.resolution}
	if item.Path != "" {
		if err := publishAudio(root, item.Path, output.Data, check); err != nil {
			if item.URL == "" {
				return nil, err
			}
			if invalid := check(); invalid != nil {
				_ = g.runner.Attachments().Delete(attachment.ResolveRefID(item.URL))
				return nil, invalid
			}
			item.Path = ""
			res["warning"] = "Audio saved as attachment only. Workspace export failed; download the attachment instead of regenerating."
		}
	}
	res["audios"] = []mediaImageSavedItem{item}
	if req.Cloud {
		res["estimatedPoints"], res["points"] = quote.EstimatedPoints, output.Points
	}
	if item.URL != "" {
		res["mediaAttachments"] = []map[string]any{{"type": "file", "previewOnly": true, "filename": item.Filename, "url": item.URL, "mime": item.Mime}}
	}
	return res, nil
}
