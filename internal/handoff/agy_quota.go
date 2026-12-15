package handoff

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/turnstream"
)

func readAgyQuota(ctx context.Context) cliQuotaResponse {
	bin := resolveAgyBinary()
	geminiBin, useAgy := turnstream.ResolveGeminiTurnBinary("auto")
	if bin == "" && useAgy {
		bin = geminiBin
	}
	data := runQuotaCommand(ctx, bin, []string{"usage", "--json"}, nil)
	return cliQuotaResponse{
		Quota:         parseAgyQuota(data, time.Now()),
		GeminiUsesAgy: useAgy && geminiBin == bin,
	}
}

type agyQuotaBucket struct {
	ID        string   `json:"id"`
	Window    string   `json:"window"`
	Remaining *float64 `json:"remaining_fraction"`
	ResetTime string   `json:"reset_time"`
}

func parseAgyQuota(data []byte, now time.Time) *LocalCLIQuotaSnapshot {
	var doc struct {
		Status  string `json:"status"`
		Command struct {
			Name string `json:"name"`
			Data struct {
				Groups []struct {
					Buckets []agyQuotaBucket `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if json.Unmarshal(data, &doc) != nil || doc.Status != "SUCCESS" || doc.Command.Name != "usage" {
		return nil
	}
	// Use stable bucket IDs rather than the order or localized descriptions.
	snap := &LocalCLIQuotaSnapshot{Source: "cli", UpdatedAt: now.UnixMilli()}
	for _, family := range []string{"gemini", "3p"} {
		group := LocalCLIQuotaGroup{Family: family}
		for _, source := range doc.Command.Data.Groups {
			for _, b := range source.Buckets {
				if b.ID != family+"-"+b.Window || b.Remaining == nil || *b.Remaining < 0 || *b.Remaining > 1 {
					continue
				}
				remaining := roundOneDecimal(*b.Remaining * 100)
				w := &LocalCLIQuotaWindow{RemainingPercent: &remaining}
				if s := strings.TrimSpace(b.ResetTime); s != "" {
					reset, err := time.Parse(time.RFC3339, s)
					if err != nil || !reset.After(now) {
						continue
					}
					w.ResetsAt = reset.UnixMilli()
				}
				switch b.Window {
				case "5h":
					w.WindowMinutes = 300
					group.Primary = w
				case "weekly":
					w.WindowMinutes = 10080
					group.Secondary = w
				}
			}
		}
		if group.Primary != nil || group.Secondary != nil {
			snap.Groups = append(snap.Groups, group)
		}
	}
	if len(snap.Groups) == 0 {
		return nil
	}
	return snap
}
