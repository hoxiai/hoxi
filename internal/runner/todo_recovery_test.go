package runner

import (
	"reflect"
	"testing"

	"github.com/hoxiai/hoxi/internal/canonical"
	"github.com/hoxiai/hoxi/internal/runner/sessionstore"
)

func TestExtractLatestSessionTodosHandlesLegacyUpdateSteps(t *testing.T) {
	t.Parallel()
	turns := []MessageTurn{
		{Info: MessageInfo{ID: "msg_u", Role: "user"}},
		{
			Info: MessageInfo{ID: "msg_a", Role: "assistant"},
			Parts: []MessagePart{
				{
					ID:   "prt_1",
					Type: "tool",
					Tool: "update_steps",
					State: &ToolState{
						Status: "completed",
						Input: map[string]interface{}{
							"steps": []interface{}{
								map[string]interface{}{"title": "Step A", "status": "done"},
								map[string]interface{}{"title": "Step B", "status": "skipped"},
								map[string]interface{}{"title": "Step C", "status": "failed"},
								map[string]interface{}{"title": "Step D", "status": "in_progress"},
							},
						},
					},
				},
			},
		},
	}
	got := extractLatestSessionTodos(turns)
	want := []NativeTodoItem{
		{Content: "Step A", Status: "completed"},
		{Content: "Step B", Status: "cancelled"},
		{Content: "Step C", Status: "failed"},
		{Content: "Step D", Status: "in_progress"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("extractLatestSessionTodos = %#v, want %#v", got, want)
	}

	for _, tool := range []string{"update_steps", "write_todos", "todo_write", "update_plan"} {
		if sessionstore.IsRunnerEditingTool(tool) {
			t.Fatalf("IsRunnerEditingTool(%q) = true, want false", tool)
		}
		if canonical.IsMutatingToolCall(tool, nil) {
			t.Fatalf("IsMutatingToolCall(%q) = true, want false", tool)
		}
	}
}
