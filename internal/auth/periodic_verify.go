package auth

import (
	"context"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	defaultPeriodicVerifyInterval = 6 * time.Hour
	defaultPeriodicVerifyTick     = 15 * time.Minute
)

var (
	periodicVerifyInterval = defaultPeriodicVerifyInterval
	periodicVerifyTick     = defaultPeriodicVerifyTick
	verifyNowFunc          = time.Now
)

// StartPeriodicVerify periodically refreshes the stored device token while the
// desktop process stays open across days, keeping user_tokens.last_used_at
// accurate and detecting remote token revocations promptly.
func (s *Service) StartPeriodicVerify(ctx context.Context) {
	if s == nil || ctx == nil {
		return
	}
	go s.runPeriodicVerifyLoop(ctx)
}

func (s *Service) runPeriodicVerifyLoop(ctx context.Context) {
	tick := periodicVerifyTick
	if tick <= 0 {
		tick = defaultPeriodicVerifyTick
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.verifyIfDue()
		}
	}
}

func (s *Service) verifyIfDue() {
	if hoxipaths.AuxiliaryNetworkDisabled() {
		return
	}
	interval := periodicVerifyInterval
	if interval <= 0 {
		interval = defaultPeriodicVerifyInterval
	}

	s.mu.RLock()
	current := s.current
	baseURL := s.serverBaseURL
	generation := s.generation
	s.mu.RUnlock()

	if current == nil || current.DeviceToken == "" {
		return
	}
	if !current.LastVerifiedAt.IsZero() && verifyNowFunc().Sub(current.LastVerifiedAt) < interval {
		return
	}
	s.verifyBackground(current, baseURL, generation)
}
