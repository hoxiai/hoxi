package computer

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	defaultBadgePollInterval  = 400 * time.Millisecond
	minBadgeWatchInterval     = 500 * time.Millisecond
	maxBadgeWatchInterval     = 30 * time.Second
	defaultBadgeWatchInterval = 1500 * time.Millisecond
)

// BadgeSnapshot is a read-only unread badge view for a single running,
// non-blocked application (such as macOS Dock AXStatusLabel).
type BadgeSnapshot struct {
	AppID    string `json:"appID"`
	PID      int    `json:"pid"`
	Name     string `json:"name"`
	BundleID string `json:"bundleID,omitempty"`
	Badge    string `json:"badge"`
}

// BadgeChangeEvent is emitted by WatchBadges whenever an allowed running
// application's unread badge value changes.
type BadgeChangeEvent struct {
	AppID         string `json:"appID"`
	PID           int    `json:"pid"`
	Name          string `json:"name"`
	BundleID      string `json:"bundleID,omitempty"`
	PreviousBadge string `json:"previousBadge"`
	Badge         string `json:"badge"`
	ChangedAt     int64  `json:"changedAt"`
}

func appBundleStem(rawPath string) string {
	lower := strings.ToLower(strings.TrimSpace(rawPath))
	if lower == "" {
		return ""
	}
	slash := filepath.ToSlash(lower)
	if idx := strings.Index(slash, ".app/"); idx >= 0 {
		slash = slash[:idx]
	} else {
		slash = strings.TrimSuffix(slash, ".app")
	}
	return filepath.Base(slash)
}

func matchesBadgeAppFilter(app App, filter string) bool {
	q := strings.ToLower(strings.TrimSpace(filter))
	if q == "" {
		return true
	}
	if strings.ToLower(strings.TrimSpace(app.ID)) == q ||
		strings.ToLower(strings.TrimSpace(app.Name)) == q ||
		strings.ToLower(strings.TrimSpace(app.BundleID)) == q {
		return true
	}
	if base := strings.ToLower(strings.TrimSpace(filepath.Base(app.Path))); base != "" && base != "." && base == q {
		return true
	}
	if stem := appBundleStem(app.Path); stem != "" && stem != "." && stem == q {
		return true
	}
	return false
}

// Badges returns the live read-only OS unread badge state for running,
// non-blocked applications, optionally filtered by app name, bundleID, or ID.
func (s *Service) Badges(ctx context.Context, filterApp string) ([]BadgeSnapshot, error) {
	apps, err := s.Apps(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]BadgeSnapshot, 0, len(apps))
	for _, app := range apps {
		if app.Blocked || !matchesBadgeAppFilter(app, filterApp) {
			continue
		}
		if filterApp == "" && app.Badge == "" {
			continue
		}
		out = append(out, BadgeSnapshot{
			AppID:    app.ID,
			PID:      app.PID,
			Name:     app.Name,
			BundleID: app.BundleID,
			Badge:    app.Badge,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].AppID < out[j].AppID
	})
	return out, nil
}

func (s *Service) badgeStepInterval(requested time.Duration) time.Duration {
	s.mu.Lock()
	override := s.badgePollInterval
	s.mu.Unlock()
	if override > 0 {
		return override
	}
	if requested <= 0 {
		return defaultBadgeWatchInterval
	}
	if requested < minBadgeWatchInterval {
		return minBadgeWatchInterval
	}
	if requested > maxBadgeWatchInterval {
		return maxBadgeWatchInterval
	}
	return requested
}

// WatchBadges monitors read-only OS unread badges for non-blocked running apps
// without taking screenshots or changing window focus, emitting an event
// whenever a badge changes. The channel closes when ctx is canceled.
func (s *Service) WatchBadges(ctx context.Context, filterApp string, interval time.Duration) (<-chan BadgeChangeEvent, error) {
	_, ch, err := s.WatchBadgesWithInitial(ctx, filterApp, interval)
	return ch, err
}

// WatchBadgesWithInitial performs a single initial badge snapshot and begins
// watching from that exact baseline so callers (such as SSE streams) never miss
// or duplicate a change between initial state and live deltas.
func (s *Service) WatchBadgesWithInitial(ctx context.Context, filterApp string, interval time.Duration) ([]BadgeSnapshot, <-chan BadgeChangeEvent, error) {
	if ctx == nil {
		return nil, nil, errors.New("context_required")
	}
	initial, err := s.Badges(ctx, filterApp)
	if err != nil {
		return nil, nil, err
	}
	prev := make(map[string]BadgeSnapshot, len(initial))
	for _, b := range initial {
		prev[b.AppID] = b
	}
	ch := make(chan BadgeChangeEvent, 32)
	step := s.badgeStepInterval(interval)

	go func() {
		defer close(ch)
		for {
			if sleepContext(ctx, step) != nil {
				return
			}
			curList, err := s.Badges(ctx, filterApp)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			nowMs := s.now().UnixMilli()
			seen := make(map[string]struct{}, len(curList))
			for _, cur := range curList {
				seen[cur.AppID] = struct{}{}
				old, existed := prev[cur.AppID]
				if (!existed && cur.Badge != "") || (existed && old.Badge != cur.Badge) {
					ev := BadgeChangeEvent{
						AppID:         cur.AppID,
						PID:           cur.PID,
						Name:          cur.Name,
						BundleID:      cur.BundleID,
						PreviousBadge: old.Badge,
						Badge:         cur.Badge,
						ChangedAt:     nowMs,
					}
					select {
					case ch <- ev:
					case <-ctx.Done():
						return
					default:
					}
				}
				prev[cur.AppID] = cur
			}
			for id, old := range prev {
				if _, ok := seen[id]; ok {
					continue
				}
				if old.Badge != "" {
					ev := BadgeChangeEvent{
						AppID:         old.AppID,
						PID:           old.PID,
						Name:          old.Name,
						BundleID:      old.BundleID,
						PreviousBadge: old.Badge,
						Badge:         "",
						ChangedAt:     nowMs,
					}
					select {
					case ch <- ev:
					case <-ctx.Done():
						return
					default:
					}
				}
				delete(prev, id)
			}
		}
	}()

	return initial, ch, nil
}
