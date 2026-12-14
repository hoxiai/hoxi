package turnstream

import (
	"reflect"
	"testing"
)

func TestNormalizeRunnerToolTodos(t *testing.T) {
	t.Parallel()

	t.Run("antigravity update_steps maps steps and statuses into canonical todos", func(t *testing.T) {
		norm, title, clean := normalizeRunnerTool("update_steps", map[string]interface{}{
			"steps": []interface{}{
				map[string]interface{}{"title": "Resolve model config", "status": "done"},
				map[string]interface{}{"title": "Wire UI", "status": "in_progress"},
				map[string]interface{}{"title": "Skip optional step", "status": "skipped"},
				map[string]interface{}{"title": "Broken step", "status": "failed"},
				map[string]interface{}{"title": "Final checks", "status": "pending"},
			},
		})
		if norm != "todowrite" {
			t.Fatalf("normTool = %q, want todowrite", norm)
		}
		if title != "" {
			t.Fatalf("title = %q, want empty", title)
		}
		if _, hasRaw := clean["steps"]; hasRaw {
			t.Fatalf("expected raw steps key removed, got %#v", clean)
		}
		want := []map[string]interface{}{
			{"content": "Resolve model config", "status": "completed"},
			{"content": "Wire UI", "status": "in_progress"},
			{"content": "Skip optional step", "status": "cancelled"},
			{"content": "Broken step", "status": "failed"},
			{"content": "Final checks", "status": "pending"},
		}
		if !reflect.DeepEqual(clean["todos"], want) {
			t.Fatalf("todos = %#v, want %#v", clean["todos"], want)
		}
	})

	t.Run("gemini write_todos, codex update_plan, and claude TodoWrite normalize consistently", func(t *testing.T) {
		cases := []struct {
			name  string
			input map[string]interface{}
			want  []map[string]interface{}
		}{
			{
				name: "write_todos",
				input: map[string]interface{}{
					"todos": []interface{}{
						map[string]interface{}{"description": "Inspect logs", "status": "in_progress"},
					},
				},
				want: []map[string]interface{}{
					{"content": "Inspect logs", "status": "in_progress"},
				},
			},
			{
				name: "update_plan",
				input: map[string]interface{}{
					"plan": []interface{}{
						map[string]interface{}{"step": "Refactor parser", "status": "completed"},
					},
				},
				want: []map[string]interface{}{
					{"content": "Refactor parser", "status": "completed"},
				},
			},
			{
				name: "TodoWrite",
				input: map[string]interface{}{
					"todos": []interface{}{
						map[string]interface{}{"id": "1", "content": `"Run tests"`, "status": "pending", "priority": "high"},
					},
				},
				want: []map[string]interface{}{
					{"id": "1", "content": `"Run tests"`, "status": "pending", "priority": "high"},
				},
			},
			{
				name: "update_steps",
				input: map[string]interface{}{
					"steps": `[{"status":"done","title":"Encoded JSON steps"}]`,
				},
				want: []map[string]interface{}{
					{"content": "Encoded JSON steps", "status": "completed"},
				},
			},
			{
				name: "update_steps",
				input: map[string]interface{}{
					"steps": `"[{\"status\":\"done\",\"title\":\"Double-quoted transcript steps\"}]"`,
				},
				want: []map[string]interface{}{
					{"content": "Double-quoted transcript steps", "status": "completed"},
				},
			},
		}
		for _, tc := range cases {
			norm, _, clean := normalizeRunnerTool(tc.name, tc.input)
			if norm != "todowrite" {
				t.Fatalf("%s: normTool = %q, want todowrite", tc.name, norm)
			}
			if !reflect.DeepEqual(clean["todos"], tc.want) {
				t.Fatalf("%s: todos = %#v, want %#v", tc.name, clean["todos"], tc.want)
			}
		}
	})
}

func TestAgyTurnTranslatorNormalizesUpdateStepsLifecycle(t *testing.T) {
	t.Parallel()
	tr := NewTurnTranslator("ses_agy", "antigravity", "msg_a", "msg_u", "antigravity", "gemini-4-neon", "build", "")

	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"update_steps","tool_info":{"name":"update_steps","parameters":{"steps":[{"status":"in_progress","title":"Implement backend"},{"status":"pending","title":"Add tests"}]}}}}`)
	part := tr.partsByID["prt_msg_a_tool_2"]
	if part == nil || part.Tool != "todowrite" {
		t.Fatalf("ACTIVE update_steps part = %#v, want tool=todowrite", part)
	}
	wantActive := []map[string]interface{}{
		{"content": "Implement backend", "status": "in_progress"},
		{"content": "Add tests", "status": "pending"},
	}
	if !reflect.DeepEqual(part.State.Input["todos"], wantActive) {
		t.Fatalf("ACTIVE todos = %#v, want %#v", part.State.Input["todos"], wantActive)
	}

	// DONE with updated steps must replace ACTIVE todos rather than keeping stale state.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":2,"state":"DONE","step_type":"tool","tool_name":"update_steps","tool_info":{"name":"update_steps","parameters":{"steps":[{"status":"done","title":"Implement backend"},{"status":"in_progress","title":"Add tests"}]},"output":"OK"}}}`)
	wantDone := []map[string]interface{}{
		{"content": "Implement backend", "status": "completed"},
		{"content": "Add tests", "status": "in_progress"},
	}
	if !reflect.DeepEqual(part.State.Input["todos"], wantDone) {
		t.Fatalf("DONE updated todos = %#v, want %#v", part.State.Input["todos"], wantDone)
	}
	if _, hasRaw := part.State.Input["steps"]; hasRaw {
		t.Fatalf("DONE input should not keep raw steps: %#v", part.State.Input)
	}

	// DONE without parameters must retain ACTIVE normalized todos.
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"update_steps","tool_info":{"name":"update_steps","parameters":{"steps":[{"status":"done","title":"Ship fix"}]}}}}`)
	tr.FeedLine(`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":3,"state":"DONE","step_type":"tool","tool_name":"update_steps","tool_info":{"name":"update_steps","output":"OK"}}}`)
	part3 := tr.partsByID["prt_msg_a_tool_3"]
	want3 := []map[string]interface{}{{"content": "Ship fix", "status": "completed"}}
	if part3 == nil || part3.Tool != "todowrite" || !reflect.DeepEqual(part3.State.Input["todos"], want3) {
		t.Fatalf("DONE empty-params part = %#v, want todos %#v", part3, want3)
	}
}
