package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
)

type cliStringSlice []string

func (s *cliStringSlice) String() string {
	return strings.Join(*s, ",")
}

func (s *cliStringSlice) Set(val string) error {
	for _, part := range strings.Split(val, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			*s = append(*s, trimmed)
		}
	}
	return nil
}

func reorderImageFlagsFirst(args []string) []string {
	valueFlags := map[string]bool{
		"-m": true, "--model": true,
		"--provider": true,
		"--aspect":   true,
		"--size":     true,
		"--count":    true,
		"-o":         true, "--out": true,
		"--in":      true,
		"--dir":     true,
		"--address": true,
		"--session": true,
		"-p":        true, "--prompt": true,
	}
	var flags []string
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && valueFlags[a] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

func runImageCommand(
	ctx context.Context,
	args []string,
	cwd string,
	defaultBridgeAddr string,
	bootHeadless HeadlessBootFunc,
	stdout, stderr io.Writer,
) int {
	sub := "generate"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(strings.TrimSpace(args[0]), "-") {
		switch strings.ToLower(strings.TrimSpace(args[0])) {
		case "generate", "gen", "models", "list", "help":
			sub = strings.ToLower(strings.TrimSpace(args[0]))
			rest = args[1:]
		}
	}
	if sub == "help" {
		printImageHelp(stdout)
		return 0
	}

	fs := flag.NewFlagSet("hoxi image", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		modelSpec   string
		providerID  string
		aspectRatio string
		imageSize   string
		count       int
		outPath     string
		dir         string
		bridgeAddr  string
		sessionID   string
		promptFlag  string
		inputs      cliStringSlice
		showHelp    bool
	)
	fs.StringVar(&modelSpec, "model", "", "image model override (provider/model or model-id)")
	fs.StringVar(&modelSpec, "m", "", "shorthand for --model")
	fs.StringVar(&providerID, "provider", "", "provider ID override")
	fs.StringVar(&aspectRatio, "aspect", "1:1", "aspect ratio: 1:1 | 16:9 | 9:16 | 4:3 | 3:4")
	fs.StringVar(&imageSize, "size", "1K", "resolution tier: 1K | 2K | 4K")
	fs.IntVar(&count, "count", 1, "number of images to generate (1-4)")
	fs.StringVar(&outPath, "out", "", "workspace-relative output file path (e.g. assets/hero.png)")
	fs.StringVar(&outPath, "o", "", "shorthand for --out")
	fs.Var(&inputs, "in", "workspace-relative reference image path (repeatable)")
	fs.StringVar(&dir, "dir", cwd, "workspace directory")
	fs.StringVar(&bridgeAddr, "address", defaultBridgeAddr, "Hoxi gateway loopback address")
	fs.StringVar(&sessionID, "session", "", "optional session ID")
	fs.StringVar(&promptFlag, "prompt", "", "image generation prompt")
	fs.StringVar(&promptFlag, "p", "", "shorthand for --prompt")
	fs.BoolVar(&showHelp, "help", false, "show help")
	fs.BoolVar(&showHelp, "h", false, "show help")

	if err := fs.Parse(reorderImageFlagsFirst(rest)); err != nil {
		return 2
	}
	if showHelp {
		printImageHelp(stdout)
		return 0
	}
	if absDir, err := filepath.Abs(dir); err == nil {
		dir = absDir
	}

	client, cleanup, err := ConnectOrSpawn(ctx, bridgeAddr, dir, bootHeadless)
	if err != nil {
		fmt.Fprintf(stderr, "Error connecting to Hoxi gateway: %v\n", err)
		return 1
	}
	defer cleanup()

	if sub == "models" || sub == "list" {
		var caps struct {
			OK          bool `json:"ok"`
			ImageModels []struct {
				ProviderID string `json:"providerID"`
				ModelID    string `json:"modelID"`
				Name       string `json:"name"`
				Protocol   string `json:"protocol"`
			} `json:"imageModels"`
		}
		if err := client.doJSON(ctx, http.MethodGet, "/api/hoxi/media/capabilities", nil, &caps); err != nil {
			fmt.Fprintf(stderr, "Error querying media capabilities: %v\n", err)
			return 1
		}
		if len(caps.ImageModels) == 0 {
			fmt.Fprintln(stdout, "No image generation models configured.")
			return 0
		}
		for _, m := range caps.ImageModels {
			label := strings.TrimSpace(m.Name)
			if label == "" || label == m.ModelID {
				fmt.Fprintf(stdout, "%s/%s (%s)\n", m.ProviderID, m.ModelID, m.Protocol)
			} else {
				fmt.Fprintf(stdout, "%s/%s — %s (%s)\n", m.ProviderID, m.ModelID, label, m.Protocol)
			}
		}
		return 0
	}

	prompt := strings.TrimSpace(promptFlag)
	if prompt == "" && fs.NArg() > 0 {
		prompt = strings.TrimSpace(strings.Join(fs.Args(), " "))
	}
	if prompt == "" {
		fmt.Fprintln(stderr, "Error: image prompt is required (usage: hoxi image generate \"<prompt>\" [--out path])")
		return 2
	}

	modelID := strings.TrimSpace(modelSpec)
	provID := strings.TrimSpace(providerID)
	if provID == "" && strings.Contains(modelID, "/") {
		parts := strings.SplitN(modelID, "/", 2)
		provID = strings.TrimSpace(parts[0])
		modelID = strings.TrimSpace(parts[1])
	}

	reqBody := map[string]any{
		"prompt":      prompt,
		"providerID":  provID,
		"modelID":     modelID,
		"aspectRatio": aspectRatio,
		"imageSize":   imageSize,
		"count":       count,
		"sessionID":   sessionID,
		"directory":   dir,
		"inputPaths":  []string(inputs),
		"outputPath":  outPath,
	}
	var res struct {
		OK                bool     `json:"ok"`
		Error             string   `json:"error"`
		ErrorCode         string   `json:"errorCode"`
		HTTPStatus        int      `json:"httpStatus"`
		ProviderID        string   `json:"providerID"`
		ModelID           string   `json:"modelID"`
		RequestedSize     string   `json:"requestedSize"`
		RequestedCount    int      `json:"requestedCount"`
		Balance           *float64 `json:"balance"`
		EstimatedCost     *float64 `json:"estimatedCost"`
		Currency          string   `json:"currency"`
		Tier              string   `json:"tier"`
		SuggestedSize     string   `json:"suggestedSize"`
		AlternativeModels []string `json:"alternativeModels"`
		FallbackHint      string   `json:"fallbackHint"`
		Text              string   `json:"text"`
		Images            []struct {
			Filename string `json:"filename"`
			Mime     string `json:"mime"`
			URL      string `json:"url"`
			Path     string `json:"path"`
		} `json:"images"`
	}
	if err := client.doJSON(ctx, http.MethodPost, "/api/hoxi/media/image", reqBody, &res); err != nil {
		fmt.Fprintf(stderr, "Error generating image: %v\n", err)
		return 1
	}
	if !res.OK {
		errMsg := firstNonEmpty(res.Error, "unknown error")
		fmt.Fprintf(stderr, "Error generating image: %s\n", errMsg)
		if res.HTTPStatus == http.StatusPaymentRequired || res.ErrorCode == "insufficient_balance" {
			targetModel := strings.Trim(res.ProviderID+"/"+res.ModelID, "/")
			tierLabel := firstNonEmpty(res.RequestedSize, imageSize, "1K")
			fmt.Fprintf(stderr, "  Cause: upstream billing/tier rejection (HTTP %d, code=%s) for model=%s size=%s count=%d\n",
				max(res.HTTPStatus, http.StatusPaymentRequired),
				firstNonEmpty(res.ErrorCode, "insufficient_balance"),
				firstNonEmpty(targetModel, "default"),
				tierLabel,
				max(res.RequestedCount, count),
			)
			if res.Balance != nil || res.EstimatedCost != nil {
				unit := strings.TrimSpace(res.Currency)
				if unit != "" {
					unit = " " + unit
				}
				var parts []string
				if res.Balance != nil {
					parts = append(parts, fmt.Sprintf("remaining balance=%g%s", *res.Balance, unit))
				}
				if res.EstimatedCost != nil {
					parts = append(parts, fmt.Sprintf("estimated cost=%g%s", *res.EstimatedCost, unit))
				}
				if strings.TrimSpace(res.Tier) != "" {
					parts = append(parts, "required tier="+strings.TrimSpace(res.Tier))
				}
				fmt.Fprintf(stderr, "  Billing: %s\n", strings.Join(parts, ", "))
			} else if strings.EqualFold(tierLabel, "2K") || strings.EqualFold(tierLabel, "4K") {
				fmt.Fprintf(stderr, "  Billing: upstream gateway did not include numeric balance; higher resolution tiers (%s) often cost more per image or require a higher plan tier even when remaining balance > 0 and --size 1K succeeds.\n", tierLabel)
			}
			if strings.TrimSpace(res.FallbackHint) != "" {
				fmt.Fprintf(stderr, "  Next step: %s\n", strings.TrimSpace(res.FallbackHint))
			}
			if strings.TrimSpace(res.SuggestedSize) != "" {
				fmt.Fprintf(stderr, "  Try lower tier: hoxi image generate %q --size %s\n", prompt, strings.TrimSpace(res.SuggestedSize))
			}
			if len(res.AlternativeModels) > 0 {
				fmt.Fprintf(stderr, "  Alternative configured models: %s (or run `hoxi image models`)\n", strings.Join(res.AlternativeModels, ", "))
			}
		}
		return 1
	}

	fmt.Fprintf(stdout, "Generated %d image(s) via %s/%s\n", len(res.Images), res.ProviderID, res.ModelID)
	if strings.TrimSpace(res.Text) != "" {
		fmt.Fprintf(stdout, "Notes: %s\n", strings.TrimSpace(res.Text))
	}
	for idx, img := range res.Images {
		loc := firstNonEmpty(img.Path, img.URL, img.Filename)
		fmt.Fprintf(stdout, "  [%d] %s (%s)\n", idx+1, loc, img.Mime)
	}
	return 0
}

func printImageHelp(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  hoxi image generate "<prompt>" [flags]   Generate or edit images via configured image models
  hoxi image models                        List configured image generation models

Flags:
  -o, --out <path>       Workspace-relative output file path (e.g. public/banner.png)
      --in <path>        Reference image inside workspace (repeatable for image editing)
      --aspect <ratio>   Aspect ratio: 1:1 (default) | 16:9 | 9:16 | 4:3 | 3:4
      --size <tier>      Resolution tier: 1K (default) | 2K | 4K (if 2K/4K hits HTTP 402 balance/tier limits, retry with --size 1K or another --model)
      --count <n>        Number of images to generate (1-4)
  -m, --model <id>       Image model override (provider/model or model-id)
      --dir <path>       Workspace directory (defaults to current working directory)

Notes:
  - Hoxi routes image generation directly to your configured provider/model (never silently switching to an unselected provider).
  - Inside Native Agent sessions, use the built-in hoxi_image tool; inside external CLI sessions, use this command.`)
}
