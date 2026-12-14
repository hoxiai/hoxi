package llm

import (
	"context"
	"encoding/json"
)

// AudioPrompt never carries a path, session identifier, base URL or credentials.
// Keep routing and delivery on the host side of the extension boundary.
type AudioPrompt struct {
	Prompt          string   `json:"prompt"`
	Lyrics          string   `json:"lyrics,omitempty"`
	Instrumental    *bool    `json:"instrumental,omitempty"`
	DurationSeconds *float64 `json:"durationSeconds,omitempty"`
	Loop            *bool    `json:"loop,omitempty"`
}

const MaxGeneratedAudioBytes = 32 << 20

// AudioOperation is built from a trusted adapter, not arbitrary tool arguments.
type AudioOperation struct {
	Provider string
	Endpoint string
	Body     json.RawMessage
}

type AudioOutput struct {
	Data   []byte
	URL    string
	Points float64
}

// AudioQuote binds one account and one immutable request. Only the host can
// authorize execution, after presenting the estimate on the desktop.
type AudioQuote struct {
	EstimatedPoints int
	Run             func(context.Context) (AudioOutput, error)
}

type AudioGenerator interface {
	Supports(ModelSlot, string) bool
	CloudModels(ModelSlot) []SlotModelOption
	Build(ModelSlot, string, AudioPrompt) (AudioOperation, error)
	Quote(context.Context, AudioOperation) (AudioQuote, error)
	Decode([]byte) (AudioOutput, error)
}
