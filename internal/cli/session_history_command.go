package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/hoxiai/hoxi/internal/runner"
)

func (c *Client) GetSessionHistory(
	ctx context.Context,
	sessionID, directory string,
	q runner.SessionHistoryQuery,
) (runner.SessionHistoryPage, error) {
	params := url.Values{}
	if strings.TrimSpace(directory) != "" {
		params.Set("directory", directory)
	}
	if q.Turn > 0 {
		params.Set("turn", strconv.Itoa(q.Turn))
	}
	if q.Before > 0 {
		params.Set("before", strconv.Itoa(q.Before))
	}
	if q.Limit > 0 {
		params.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.MaxBytes > 0 {
		params.Set("maxBytes", strconv.Itoa(q.MaxBytes))
	}
	endpoint := "/api/hoxi/sessions/" + url.PathEscape(strings.TrimSpace(sessionID)) + "/history"
	if encoded := params.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	var out runner.SessionHistoryPage
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &out); err != nil {
		return runner.SessionHistoryPage{}, err
	}
	return out, nil
}

func runSessionHistoryCommand(
	ctx context.Context,
	args []string,
	cwd string,
	defaultBridgeAddr string,
	bootHeadless HeadlessBootFunc,
	stdout, stderr io.Writer,
) int {
	fs := flag.NewFlagSet("hoxi sessions history", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		dir      string
		session  string
		turn     int
		before   int
		limit    int
		maxBytes int
		asJSON   bool
	)
	fs.StringVar(&dir, "dir", cwd, "workspace directory")
	fs.StringVar(&session, "session", "", "session ID")
	fs.IntVar(&turn, "turn", 0, "1-based turn number to inspect")
	fs.IntVar(&before, "before", 0, "return turns strictly before this 1-based turn number")
	fs.IntVar(&limit, "limit", 5, "maximum number of turns to return (1..20)")
	fs.IntVar(&maxBytes, "max-bytes", 16384, "maximum rendered response bytes")
	fs.BoolVar(&asJSON, "json", false, "output raw JSON")

	// Allow positional session ID before flags: `hoxi sessions history ses_xxx --turn 2`.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		session = strings.TrimSpace(args[0])
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if session == "" && fs.NArg() > 0 {
		session = strings.TrimSpace(fs.Arg(0))
	}
	if session == "" {
		fmt.Fprintln(stderr, "Usage: hoxi sessions history <sessionID> [--turn N | --before N --limit 5] [--json]")
		return 2
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}

	client, cleanup, err := ConnectOrSpawn(ctx, defaultBridgeAddr, dir, bootHeadless)
	if err != nil {
		fmt.Fprintf(stderr, "Error connecting to Hoxi: %v\n", err)
		return 1
	}
	defer cleanup()

	page, err := client.GetSessionHistory(ctx, session, dir, runner.SessionHistoryQuery{
		Turn:     turn,
		Before:   before,
		Limit:    limit,
		MaxBytes: maxBytes,
	})
	if err != nil {
		fmt.Fprintf(stderr, "Error reading session history: %v\n", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(page)
		return 0
	}
	if len(page.Turns) == 0 {
		fmt.Fprintf(stdout, "Session %s has %d turn(s); no turns matched the requested range.\n", page.SessionID, page.TotalTurns)
		return 0
	}
	fmt.Fprintf(stdout, "Session %s (turns %d..%d of %d, hasMore=%v)\n\n", page.SessionID, page.FromTurn, page.ToTurn, page.TotalTurns, page.HasMore)
	for _, t := range page.Turns {
		fmt.Fprintf(stdout, "=== Turn %d ===\n", t.Turn)
		if t.User != "" {
			fmt.Fprintf(stdout, "User:\n%s\n\n", t.User)
		}
		for _, tc := range t.Tools {
			header := fmt.Sprintf("[tool: %s (%s)]", tc.Tool, tc.Status)
			if tc.Title != "" && tc.Title != tc.Tool {
				header += " " + tc.Title
			}
			fmt.Fprintln(stdout, header)
			if tc.Input != "" {
				fmt.Fprintf(stdout, "  input: %s\n", tc.Input)
			}
			if tc.Output != "" {
				fmt.Fprintf(stdout, "  output: %s\n", tc.Output)
			}
		}
		if t.Reply != "" {
			fmt.Fprintf(stdout, "Assistant:\n%s\n\n", t.Reply)
		}
	}
	return 0
}
