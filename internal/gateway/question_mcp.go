package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"

	"github.com/hoxiai/hoxi/internal/runner"
)

func questionMCPToolDefinition() map[string]any {
	return map[string]any{
		"name":        runner.BuiltInQuestionMCPToolName,
		"description": "Ask the user one or more structured multiple-choice questions via Hoxi's interactive desktop/mobile question card and return their answers through the normal non-error tool output channel (prefer this over built-in ask_question in headless CLI sessions so answers are never wrapped in a PreToolUse denial error).",
		"inputSchema": map[string]any{
			"type":     "object",
			"required": []string{"questions"},
			"properties": map[string]any{
				"questions": map[string]any{
					"type":        "array",
					"minItems":    1,
					"description": "One or more questions to present to the user",
					"items": map[string]any{
						"type":     "object",
						"required": []string{"question", "options"},
						"properties": map[string]any{
							"question": map[string]any{
								"type":        "string",
								"description": "The question prompt to show the user",
							},
							"header": map[string]any{
								"type":        "string",
								"description": "Optional short section header",
							},
							"options": map[string]any{
								"type":        "array",
								"minItems":    1,
								"description": "Answer choices (strings or {label, description} objects); UI adds custom Other input automatically",
								"items": map[string]any{
									"oneOf": []map[string]any{
										{"type": "string"},
										{
											"type": "object",
											"properties": map[string]any{
												"label":       map[string]any{"type": "string"},
												"description": map[string]any{"type": "string"},
											},
										},
									},
								},
							},
							"multiple": map[string]any{
								"type":        "boolean",
								"description": "Allow selecting multiple options",
							},
							"is_multi_select": map[string]any{
								"type":        "boolean",
								"description": "Alias for multiple",
							},
						},
					},
				},
			},
		},
	}
}

func (g *Gateway) executeQuestionMCPTool(
	r *http.Request,
	grant *workflowMCPGrant,
	key [sha256.Size]byte,
	rawArgs json.RawMessage,
) (any, *hostMCPError) {
	if _, active := g.lookupWorkflowMCPGrant(key); !active {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "question MCP session is no longer active"}, true), nil
	}
	if g == nil || g.runner == nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "Hoxi runner service is unavailable"}, true), nil
	}
	var args map[string]any
	if err := json.Unmarshal(rawArgs, &args); err != nil || len(args) == 0 {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "valid questions JSON payload is required"}, true), nil
	}
	output, answers, rejected, err := g.runner.AskInteractiveQuestion(
		r.Context(),
		grant.sessionID,
		grant.runtime,
		grant.messageID,
		args,
	)
	if err != nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": err.Error()}, true), nil
	}
	if rejected {
		// Still return isError: false with structured dismissed=true so models
		// distinguish an explicit user dismissal from a broken tool call.
		return workflowMCPTextResult(map[string]any{
			"ok":        true,
			"answered":  false,
			"dismissed": true,
			"message":   output,
		}, false), nil
	}
	return map[string]any{
		"isError": false,
		"content": []map[string]any{{"type": "text", "text": output}},
		"structuredContent": map[string]any{
			"ok":        true,
			"answered":  true,
			"dismissed": false,
			"answers":   answers,
			"summary":   output,
		},
	}, nil
}
