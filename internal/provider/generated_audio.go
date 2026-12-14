package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

// PrepareAudioPost pins the actual destination and credentials across desktop
// approval. Neither the adapter nor the model gets access to the connection.
func (s *Service) PrepareAudioPost(pid, mid string, op llm.AudioOperation) (string, func(context.Context) ([]byte, error), error) {
	conn, err := s.resolveImageConnection(pid, mid)
	if err != nil || !s.isProviderUsableForLocalMedia(pid) {
		return "", nil, llm.ErrUnavailable
	}
	base, err := url.Parse(strings.TrimRight(conn.BaseURL, "/"))
	if err != nil || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		(base.Scheme != "https" && !isLoopbackURL(conn.BaseURL)) {
		return "", nil, errors.New("audio provider requires HTTPS or a loopback endpoint")
	}
	switch op.Endpoint {
	case "/v1/music", "/v1/music_generation", "/v1/sound-generation":
	default:
		return "", nil, errors.New("unsupported audio endpoint")
	}
	target := strings.TrimSuffix(base.String(), "/v1") + op.Endpoint
	return base.Host, func(ctx context.Context) ([]byte, error) {
		live, err := s.resolveImageConnection(pid, mid)
		if err != nil || !s.isProviderUsableForLocalMedia(pid) || live.BaseURL != conn.BaseURL || live.APIKey != conn.APIKey || !maps.Equal(live.Headers, conn.Headers) {
			return nil, errors.New("audio provider changed during approval")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(op.Body))
		if err != nil {
			return nil, errors.New("invalid audio provider URL")
		}
		applyImageAuthHeaders(req, conn, false, false)
		if op.Endpoint != "/v1/music_generation" && conn.APIKey != "" {
			if req.Header.Get("Authorization") == "Bearer "+conn.APIKey {
				req.Header.Del("Authorization")
			}
			if req.Header.Get("xi-api-key") == "" {
				req.Header.Set("xi-api-key", conn.APIKey)
			}
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "audio/mpeg, application/json")
		return readGeneratedAudio(req, conn, 2*llm.MaxGeneratedAudioBytes+65536)
	}, nil
}

// Downloads are public HTTPS only, even for a loopback BYOK provider. No
// provider headers, cookies, signed URL logs, redirects or POST replays.
func DownloadGeneratedAudio(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Host == "" {
		return nil, errors.New("invalid audio download URL")
	}
	return readGeneratedAudio(req, imageGenConn{}, llm.MaxGeneratedAudioBytes)
}

func readGeneratedAudio(req *http.Request, conn imageGenConn, limit int64) ([]byte, error) {
	client := newSafeVideoHTTPClient(4*time.Minute, req.URL.String(), conn)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, errors.New("audio transfer failed; check the provider before retrying")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("audio transfer HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > limit {
		return nil, errors.New("empty, incomplete or oversized audio response")
	}
	return raw, nil
}
