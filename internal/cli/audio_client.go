package cli

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/hoxiai/hoxi/internal/llm"
)

// AudioModels and GenerateAudio share the authenticated loopback client with
// built-in media commands. No extension-provided URL or token is required.
func (c *Client) AudioModels(ctx context.Context, kind llm.ModelSlot, cloud bool) ([]llm.SlotModelOption, error) {
	var res struct {
		AudioGeneration bool                                    `json:"audioGeneration"`
		Slots           map[llm.ModelSlot][]llm.SlotModelOption `json:"slots"`
		Cloud           map[llm.ModelSlot][]llm.SlotModelOption `json:"cloudAudioModels"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/hoxi/media/capabilities", nil, &res); err != nil {
		return nil, err
	}
	if !res.AudioGeneration {
		return nil, errors.New("audio extension unavailable")
	}
	if cloud {
		return res.Cloud[kind], nil
	}
	return res.Slots[kind], nil
}

type AudioReceipt struct {
	OK         bool                         `json:"ok"`
	Error      string                       `json:"error"`
	ProviderID string                       `json:"providerID"`
	ModelID    string                       `json:"modelID"`
	Points     float64                      `json:"points"`
	Warning    string                       `json:"warning"`
	Audios     []struct{ Path, URL string } `json:"audios"`
}

func (c *Client) GenerateAudio(ctx context.Context, kind llm.ModelSlot, dir, session string, options map[string]any) (AudioReceipt, error) {
	var res AudioReceipt
	if kind != llm.ModelSlotMusic && kind != llm.ModelSlotSound {
		return res, errors.New("invalid audio kind")
	}
	q := url.Values{"directory": {dir}, "sessionID": {session}}
	err := c.doJSON(ctx, http.MethodPost, "/api/hoxi/media/"+string(kind)+"?"+q.Encode(), options, &res)
	if err == nil && (!res.OK || len(res.Audios) == 0 || (res.Audios[0].Path == "" && res.Audios[0].URL == "")) {
		err = errors.New(firstNonEmpty(res.Error, "no generated audio file returned"))
	}
	return res, err
}
