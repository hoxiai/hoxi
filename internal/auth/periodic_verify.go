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
	tick := periodicVerifyTick
	if tick <= 0 {
		tick = defaultPeriodicVerifyTick
	}
	interval := periodicVerifyInterval
	if interval <= 0 {
		interval = defaultPeriodicVerifyInterval
	}
	nowFn := verifyNowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	go s.runPeriodicVerifyLoop(ctx, tick, interval, nowFn)
}

func (s *Service) runPeriodicVerifyLoop(ctx context.Context, tick, interval time.Duration, nowFn func() time.Time) {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.verifyIfDueWith(interval, nowFn)
		}
	}
}

func (s *Service) verifyIfDue() {
	interval := periodicVerifyInterval
	if interval <= 0 {
		interval = defaultPeriodicVerifyInterval
	}
	nowFn := verifyNowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	s.verifyIfDueWith(interval, nowFn)
}

func (s *Service) verifyIfDueWith(interval time.Duration, nowFn func() time.Time) {
	if hoxipaths.AuxiliaryNetworkDisabled() {
		return
	}

	s.mu.RLock()
	current := s.current
	baseURL := s.serverBaseURL
	generation := s.generation
	s.mu.RUnlock()

	if current == nil || current.DeviceToken == "" {
		return
	}
	if !current.LastVerifiedAt.IsZero() && nowFn().Sub(current.LastVerifiedAt) < interval {
		return
	}
	s.verifyBackground(current, baseURL, generation)
}
