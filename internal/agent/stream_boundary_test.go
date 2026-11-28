package agent_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hoxiai/hoxi/internal/agent"
	"github.com/hoxiai/hoxi/internal/llm"
)

func TestDriversRejectTruncatedStreamsWithoutTerminalFrame(t *testing.T) {
	cases := []struct {
		name  string
		proto llm.StreamProtocol
		sse   string
	}{
		{
			name:  "openai_chat_missing_done_and_finish",
			proto: llm.ProtocolOpenAI,
			sse:   "data: {\"choices\":[{\"delta\":{\"content\":\"half sentence\"}}]}\n\n",
		},
		{
			name:  "openai_responses_missing_completed",
			proto: llm.ProtocolOpenAIResponses,
			sse:   "data: {\"type\":\"response.output_text.delta\",\"delta\":\"half\"}\n\n",
		},
		{
			name:  "anthropic_missing_message_stop",
			proto: llm.ProtocolAnthropic,
			sse:   "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"half\"}}\n\n",
		},
		{
			name:  "gemini_missing_finish_reason",
			proto: llm.ProtocolGoogle,
			sse:   "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"half\"}]}}]}\n\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := &stubStreamClient{proto: tc.proto, responses: []string{tc.sse}}
			eng := agent.NewDefaultEngine(sc)
			eng.SetStepRetryDelays(nil)

			var textEnded string
			err := eng.RunTurn(context.Background(), agent.TurnRequest{
				SessionID:   "ses_trunc",
				WorktreeDir: t.TempDir(),
				Mode:        "code",
				ProviderID:  "test",
				ModelID:     "test-model",
				UserPrompt:  "hi",
				Sink: agent.EventSinkFunc(func(evt agent.EngineEvent) {
					if evt.Kind == agent.EngineTextEnd {
						textEnded = evt.Text
					}
				}),
			})
			if !agent.IsIncompleteStreamError(err) {
				t.Fatalf("expected ErrIncompleteStream for %s, got: %v", tc.name, err)
			}
			if textEnded == "" {
				t.Fatalf("expected partial text to be sealed before returning ErrIncompleteStream")
			}
			if got := sc.callCount.Load(); got != 1 {
				t.Fatalf("expected 1 attempt after visible text was emitted, got %d", got)
			}
		})
	}
}

func TestDriversDropLengthTruncatedToolJSONAndFailOnCorruptToolJSON(t *testing.T) {
	dir := t.TempDir()
	sseLengthCut := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"Checking files...","tool_calls":[{"index":0,"id":"ok1","function":{"name":"glob","arguments":"{\"pattern\":\"*.go\"}"}},{"index":1,"id":"cut2","function":{"name":"bash","arguments":"{\"command\":\"rm -rf"}}]}}]}`,
		"",
		`data: {"choices":[{"delta":{},"finish_reason":"length"}]}`,
		"",
		`data: [DONE]`,
		"",
	}, "\n")
	sseFinish := "data: {\"choices\":[{\"delta\":{\"content\":\"Completed safely.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"

	sc := &stubStreamClient{proto: llm.ProtocolOpenAI, responses: []string{sseLengthCut, sseFinish}}
	eng := agent.NewDefaultEngine(sc)
	eng.SetStepRetryDelays(nil)

	var ranTools []string
	err := eng.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_len_cut",
		WorktreeDir: dir,
		Mode:        "code",
		ProviderID:  "openai",
		ModelID:     "gpt-5",
		UserPrompt:  "list files",
		CommandRunner: func(_ context.Context, _, cmd string) (string, int, error) {
			ranTools = append(ranTools, "bash:"+cmd)
			return "", 0, nil
		},
		Sink: agent.EventSinkFunc(func(evt agent.EngineEvent) {
			if evt.Kind == agent.EngineToolCompleted {
				ranTools = append(ranTools, evt.ToolName)
			}
		}),
	})
	if err != nil {
		t.Fatalf("expected length-truncated tool call to be safely dropped, got err: %v", err)
	}
	if len(ranTools) != 1 || ranTools[0] != "glob" {
		t.Fatalf("expected only complete 'glob' tool to run and truncated 'bash' to be dropped, got: %v", ranTools)
	}

	sseCorrupt := strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"bad1","function":{"name":"bash","arguments":"{\"command\":\"broken"}}]}}]}`,
		"",
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		"",
		`data: [DONE]`,
		"",
	}, "\n")
	scBad := &stubStreamClient{proto: llm.ProtocolOpenAI, responses: []string{sseCorrupt, sseCorrupt, sseCorrupt}}
	engBad := agent.NewDefaultEngine(scBad)
	engBad.SetStepRetryDelays(nil)
	badErr := engBad.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_bad_json",
		WorktreeDir: dir,
		Mode:        "code",
		ProviderID:  "openai",
		ModelID:     "gpt-5",
		UserPrompt:  "run",
	})
	if !agent.IsIncompleteStreamError(badErr) {
		t.Fatalf("expected ErrIncompleteStream on corrupt non-length tool JSON, got: %v", badErr)
	}
}

func TestRelayInlineThinkFilterCacheUsageAndPreDeltaAutoRetry(t *testing.T) {
	var attempts atomic.Int32
	relaySSE := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"<thi"}}]}`,
		"",
		`data: {"choices":[{"delta":{"content":"nk>Analyzing edge cases</thi"}}]}`,
		"",
		`data: {"choices":[{"delta":{"content":"nk>\nFinal answer keeps <think> literal in code."}}]}`,
		"",
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":80}}`,
		"",
		`data: [DONE]`,
		"",
	}, "\n")

	flakyClient := &flakyStreamClient{
		onOpen: func() (*http.Response, error) {
			n := attempts.Add(1)
			if n == 1 {
				return nil, errors.New("connection reset by peer")
			}
			if n == 2 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(": keepalive\n\n")),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(relaySSE)),
				Header:     make(http.Header),
			}, nil
		},
	}

	eng := agent.NewDefaultEngine(flakyClient)
	eng.SetStepRetryDelays(nil)

	var gotThink, gotText string
	var gotCacheRead int
	err := eng.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_relay",
		WorktreeDir: t.TempDir(),
		Mode:        "code",
		ProviderID:  "deepseek",
		ModelID:     "deepseek-reasoner",
		UserPrompt:  "test inline think",
		Sink: agent.EventSinkFunc(func(evt agent.EngineEvent) {
			switch evt.Kind {
			case agent.EngineThinkingEnd:
				gotThink = evt.Text
			case agent.EngineTextEnd:
				gotText = evt.Text
			case agent.EngineTurnUsage:
				if evt.Usage != nil {
					gotCacheRead = evt.Usage.CacheRead
				}
			}
		}),
	})
	if err != nil {
		t.Fatalf("expected pre-delta transient failures to recover cleanly, got: %v", err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts (2 transient pre-delta retries + 1 success), got %d", attempts.Load())
	}
	if gotThink != "Analyzing edge cases" {
		t.Fatalf("unexpected inline thinking extraction: %q", gotThink)
	}
	if gotText != "Final answer keeps <think> literal in code." {
		t.Fatalf("unexpected visible text extraction: %q", gotText)
	}
	if gotCacheRead != 80 {
		t.Fatalf("expected prompt_cache_hit_tokens=80, got %d", gotCacheRead)
	}
}

type flakyStreamClient struct {
	onOpen func() (*http.Response, error)
}

func (f *flakyStreamClient) ResolveStreamTarget(providerID, modelID string) llm.StreamTarget {
	return llm.StreamTarget{
		ProviderID:   providerID,
		ModelID:      modelID,
		BaseURL:      "https://api.example.com/v1",
		Protocol:     llm.ProtocolOpenAI,
		HasEndpoint:  true,
		ContextLimit: 128000,
		OutputLimit:  4096,
	}
}

func (f *flakyStreamClient) OpenStream(_ context.Context, _ llm.StreamHTTPRequest) (*http.Response, error) {
	return f.onOpen()
}

func TestOpenAIResponsesPostTerminalRustlsErrorAndPreTextThinkingRetry(t *testing.T) {
	const rustlsErrorFrame = `data: {"code":null,"message":"ChatGPT Codex 流读取中断: error decoding response body → request or response body error → error reading a body from connection → peer closed connection without sending TLS close_notify: https://docs.rs/rustls/latest/rustls/manual/_03_howto/index.html#unexpected-eof","param":null,"sequence_number":887,"type":"error"}`

	// 1. Trailing relay disconnect SSE error AFTER response.completed must survive cleanly.
	postTerminalSSE := strings.Join([]string{
		`data: {"type":"response.output_text.delta","item_id":"msg_1","delta":"Done cleanly."}`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","id":"msg_1","content":[{"type":"output_text","text":"Done cleanly."}]}],"usage":{"input_tokens":50,"output_tokens":5}}}`,
		rustlsErrorFrame,
		"",
	}, "\n")
	scPost := &stubStreamClient{proto: llm.ProtocolOpenAIResponses, responses: []string{postTerminalSSE}}
	engPost := agent.NewDefaultEngine(scPost)
	engPost.SetStepRetryDelays(nil)
	var postText string
	if err := engPost.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_post_term_rustls",
		WorktreeDir: t.TempDir(),
		Mode:        "code",
		ProviderID:  "subapi",
		ModelID:     "openai-codex-gpt-6.2-sol",
		UserPrompt:  "finish",
		Sink: agent.EventSinkFunc(func(evt agent.EngineEvent) {
			if evt.Kind == agent.EngineTextEnd {
				postText = evt.Text
			}
		}),
	}); err != nil {
		t.Fatalf("expected post-terminal rustls SSE error to be tolerated, got: %v", err)
	}
	if postText != "Done cleanly." || scPost.callCount.Load() != 1 {
		t.Fatalf("unexpected post-terminal result text=%q calls=%d", postText, scPost.callCount.Load())
	}

	// 2. Semantic SSE error after response.completed must NOT be swallowed.
	postSemanticErrSSE := strings.Join([]string{
		`data: {"type":"response.output_text.delta","item_id":"msg_1","delta":"Done."}`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[]}}`,
		`data: {"type":"error","code":"insufficient_quota","message":"You exceeded your current quota"}`,
		"",
	}, "\n")
	scSem := &stubStreamClient{proto: llm.ProtocolOpenAIResponses, responses: []string{postSemanticErrSSE}}
	engSem := agent.NewDefaultEngine(scSem)
	engSem.SetStepRetryDelays(nil)
	if err := engSem.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_post_term_sem",
		WorktreeDir: t.TempDir(),
		Mode:        "code",
		ProviderID:  "subapi",
		ModelID:     "openai-codex-gpt-6.2-sol",
		UserPrompt:  "finish",
	}); err == nil || !strings.Contains(err.Error(), "insufficient_quota") {
		t.Fatalf("expected semantic error after terminal frame to fail, got: %v", err)
	}

	// 3. Thinking + partial tool arguments drop BEFORE visible text -> retries cleanly and discards aborted thinking part.
	abortedThinkSSE := strings.Join([]string{
		`data: {"type":"response.reasoning_summary_text.delta","summary_index":0,"delta":"Inspecting files..."}`,
		`data: {"type":"response.output_item.done","item":{"type":"reasoning","id":"rs_1","encrypted_content":"enc_aborted"}}`,
		`data: {"type":"response.output_item.added","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"edit"}}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"filePath\":\"a.go\""}`,
		rustlsErrorFrame,
		"",
	}, "\n")
	recoveredSSE := strings.Join([]string{
		`data: {"type":"response.reasoning_summary_text.delta","summary_index":0,"delta":"Verified target."}`,
		`data: {"type":"response.output_item.done","item":{"type":"reasoning","id":"rs_2","encrypted_content":"enc_fresh"}}`,
		`data: {"type":"response.output_text.delta","item_id":"msg_2","delta":"Recovered cleanly."}`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[],"usage":{"input_tokens":60,"output_tokens":8}}}`,
		"",
	}, "\n")
	scRetry := &stubStreamClient{proto: llm.ProtocolOpenAIResponses, responses: []string{abortedThinkSSE, recoveredSSE}}
	engRetry := agent.NewDefaultEngine(scRetry)
	engRetry.SetStepRetryDelays(nil)
	thinkEndByPart := make(map[string]agent.EngineEvent)
	var recoveredText string
	if err := engRetry.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_think_retry",
		WorktreeDir: t.TempDir(),
		Mode:        "code",
		ProviderID:  "subapi",
		ModelID:     "openai-codex-gpt-6.2-sol",
		UserPrompt:  "patch",
		Sink: agent.EventSinkFunc(func(evt agent.EngineEvent) {
			switch evt.Kind {
			case agent.EngineThinkingEnd:
				thinkEndByPart[evt.PartID] = evt
			case agent.EngineTextEnd:
				recoveredText = evt.Text
			}
		}),
	}); err != nil {
		t.Fatalf("expected thinking-only mid-stream rustls drop to retry and recover, got: %v", err)
	}
	if scRetry.callCount.Load() != 2 || recoveredText != "Recovered cleanly." {
		t.Fatalf("expected 2 attempts and recovered text, got calls=%d text=%q", scRetry.callCount.Load(), recoveredText)
	}
	var sawDiscarded, sawFresh bool
	for _, ev := range thinkEndByPart {
		if disc, _ := ev.Metadata["discarded"].(bool); disc {
			if ev.Text != "" || ev.Signature != "" {
				t.Fatalf("expected discarded thinking part to clear text/signature, got: %+v", ev)
			}
			if inv, _ := ev.Metadata["signatureInvalidated"].(bool); !inv {
				t.Fatalf("expected discarded thinking part to set signatureInvalidated=true, got: %+v", ev.Metadata)
			}
			sawDiscarded = true
		} else if ev.Signature == "enc_fresh" && ev.Text == "Verified target." {
			sawFresh = true
		}
	}
	if !sawDiscarded || !sawFresh {
		t.Fatalf("expected both discarded aborted thinking and fresh thinking, got %+v", thinkEndByPart)
	}

	// 4. Cap enforcement: persistent thinking-only drops stop after 1 initial + 2 post-thinking retries = 3 calls.
	scCap := &stubStreamClient{
		proto:     llm.ProtocolOpenAIResponses,
		responses: []string{abortedThinkSSE, abortedThinkSSE, abortedThinkSSE, recoveredSSE},
	}
	engCap := agent.NewDefaultEngine(scCap)
	engCap.SetStepRetryDelays(nil)
	if err := engCap.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_think_cap",
		WorktreeDir: t.TempDir(),
		Mode:        "code",
		ProviderID:  "subapi",
		ModelID:     "openai-codex-gpt-6.2-sol",
		UserPrompt:  "patch",
	}); err == nil {
		t.Fatal("expected persistent post-thinking drops to fail once retry cap is hit")
	}
	if got := scCap.callCount.Load(); got != 3 {
		t.Fatalf("expected cap of 3 attempts (1 initial + 2 post-thinking retries), got %d", got)
	}

	// 5. Rejection: non-retryable semantic error after thinking must fail on attempt 1 without discarding reasoning.
	policyAfterThinkSSE := strings.Join([]string{
		`data: {"type":"response.reasoning_summary_text.delta","summary_index":0,"delta":"Checking request..."}`,
		`data: {"type":"error","code":"content_policy_violation","message":"blocked by content policy"}`,
		"",
	}, "\n")
	scPolicy := &stubStreamClient{proto: llm.ProtocolOpenAIResponses, responses: []string{policyAfterThinkSSE, recoveredSSE}}
	engPolicy := agent.NewDefaultEngine(scPolicy)
	engPolicy.SetStepRetryDelays(nil)
	var policyThinkEvt agent.EngineEvent
	if err := engPolicy.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_policy_after_think",
		WorktreeDir: t.TempDir(),
		Mode:        "code",
		ProviderID:  "subapi",
		ModelID:     "openai-codex-gpt-6.2-sol",
		UserPrompt:  "check",
		Sink: agent.EventSinkFunc(func(evt agent.EngineEvent) {
			if evt.Kind == agent.EngineThinkingEnd {
				policyThinkEvt = evt
			}
		}),
	}); err == nil {
		t.Fatal("expected policy error after thinking to fail")
	}
	if got := scPolicy.callCount.Load(); got != 1 {
		t.Fatalf("expected non-retryable error after thinking to stop at 1 attempt, got %d", got)
	}
	if disc, _ := policyThinkEvt.Metadata["discarded"].(bool); disc || policyThinkEvt.Text != "Checking request..." {
		t.Fatalf("expected failed non-retryable turn to preserve partial reasoning, got: %+v", policyThinkEvt)
	}

	// 6. Rejection: rustls disconnect AFTER visible text delta must NOT auto-retry (avoid duplicate text).
	afterVisibleTextSSE := strings.Join([]string{
		`data: {"type":"response.output_text.delta","item_id":"msg_3","delta":"Halfway answer"}`,
		rustlsErrorFrame,
		"",
	}, "\n")
	scVis := &stubStreamClient{proto: llm.ProtocolOpenAIResponses, responses: []string{afterVisibleTextSSE, recoveredSSE}}
	engVis := agent.NewDefaultEngine(scVis)
	engVis.SetStepRetryDelays(nil)
	var sealedText string
	if err := engVis.RunTurn(context.Background(), agent.TurnRequest{
		SessionID:   "ses_vis_rustls",
		WorktreeDir: t.TempDir(),
		Mode:        "code",
		ProviderID:  "subapi",
		ModelID:     "openai-codex-gpt-6.2-sol",
		UserPrompt:  "answer",
		Sink: agent.EventSinkFunc(func(evt agent.EngineEvent) {
			if evt.Kind == agent.EngineTextEnd {
				sealedText = evt.Text
			}
		}),
	}); err == nil {
		t.Fatal("expected rustls disconnect after visible text to fail without retrying")
	}
	if scVis.callCount.Load() != 1 || sealedText != "Halfway answer" {
		t.Fatalf("expected 1 attempt with sealed partial text, got calls=%d text=%q", scVis.callCount.Load(), sealedText)
	}
}
