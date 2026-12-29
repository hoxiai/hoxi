package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/computer"
)

type computerBatchStep struct {
	Action          string   `json:"action"`
	ElementID       int      `json:"elementID,omitempty"`
	X               *float64 `json:"x,omitempty"`
	Y               *float64 `json:"y,omitempty"`
	EndX            float64  `json:"endX,omitempty"`
	EndY            float64  `json:"endY,omitempty"`
	CoordinateSpace string   `json:"coordinateSpace,omitempty"`
	DeltaX          int      `json:"deltaX,omitempty"`
	DeltaY          int      `json:"deltaY,omitempty"`
	Button          string   `json:"button,omitempty"`
	ClickCount      int      `json:"clickCount,omitempty"`
	Modifiers       []string `json:"modifiers,omitempty"`
	Target          string   `json:"target,omitempty"`
	Refine          *bool    `json:"refine,omitempty"`
	Text            string   `json:"text,omitempty"`
	Key             string   `json:"key,omitempty"`
	Clear           bool     `json:"clear,omitempty"`
	Paste           bool     `json:"paste,omitempty"`
	ImagePath       string   `json:"imagePath,omitempty"`
}

type computerActionRequest struct {
	Action          string                  `json:"action"`
	App             string                  `json:"app,omitempty"`
	WindowID        string                  `json:"windowID,omitempty"`
	ObservationID   string                  `json:"observationID,omitempty"`
	ElementID       int                     `json:"elementID,omitempty"`
	X               *float64                `json:"x,omitempty"`
	Y               *float64                `json:"y,omitempty"`
	EndX            float64                 `json:"endX,omitempty"`
	EndY            float64                 `json:"endY,omitempty"`
	CoordinateSpace string                  `json:"coordinateSpace,omitempty"`
	DeltaX          int                     `json:"deltaX,omitempty"`
	DeltaY          int                     `json:"deltaY,omitempty"`
	Button          string                  `json:"button,omitempty"`
	ClickCount      int                     `json:"clickCount,omitempty"`
	Modifiers       []string                `json:"modifiers,omitempty"`
	Target          string                  `json:"target,omitempty"`
	Refine          *bool                   `json:"refine,omitempty"`
	Text            string                  `json:"text,omitempty"`
	Key             string                  `json:"key,omitempty"`
	Clear           bool                    `json:"clear,omitempty"`
	Paste           bool                    `json:"paste,omitempty"`
	ImagePath       string                  `json:"imagePath,omitempty"`
	Seconds         *float64                `json:"seconds,omitempty"`
	Condition       *computer.WaitCondition `json:"condition,omitempty"`
	Screenshot      bool                    `json:"screenshot,omitempty"`
	Annotate        *bool                   `json:"annotate,omitempty"`
	OCR             *bool                   `json:"ocr,omitempty"`
	Region          *computer.Rect          `json:"region,omitempty"`
	MenuPath        []string                `json:"menuPath,omitempty"`
	Steps           []computerBatchStep     `json:"steps,omitempty"`
}

func (g *Gateway) handleComputerBadges(w http.ResponseWriter, r *http.Request, watch bool) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET_required")
		return
	}
	filterApp := strings.TrimSpace(r.URL.Query().Get("app"))
	if len(filterApp) > 256 {
		writeJSONError(w, http.StatusBadRequest, "invalid_app_filter")
		return
	}
	if !watch {
		badges, err := g.computer.Badges(r.Context(), filterApp)
		if err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"badges": badges})
		return
	}

	interval := 1500 * time.Millisecond
	if rawMs := strings.TrimSpace(r.URL.Query().Get("intervalMs")); rawMs != "" {
		ms, err := strconv.Atoi(rawMs)
		if err != nil || ms < 500 || ms > 30000 {
			writeJSONError(w, http.StatusBadRequest, "invalid_interval_ms")
			return
		}
		interval = time.Duration(ms) * time.Millisecond
	}

	initial, err := g.computer.Badges(r.Context(), filterApp)
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}
	events, err := g.computer.WatchBadges(r.Context(), filterApp, interval)
	if err != nil {
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming_unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	writeSSE := func(eventName string, payload any) bool {
		raw, mErr := json.Marshal(payload)
		if mErr != nil {
			return false
		}
		if _, wErr := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventName, raw); wErr != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !writeSSE("snapshot", map[string]any{"badges": initial}) {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-events:
			if !open {
				return
			}
			if !writeSSE("badge", ev) {
				return
			}
		case <-heartbeat.C:
			if _, wErr := fmt.Fprint(w, ": keepalive\n\n"); wErr != nil {
				return
			}
			flusher.Flush()
		}
	}
}
