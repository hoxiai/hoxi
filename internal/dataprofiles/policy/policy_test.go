package policy

import "testing"

func TestIsMutatingAction(t *testing.T) {
	tests := []struct {
		name     string
		in       ActionInput
		mutating bool
	}{
		{name: "list", in: ActionInput{Action: "list"}, mutating: false},
		{name: "test", in: ActionInput{Action: "test"}, mutating: false},
		{name: "ssh_list_forwards", in: ActionInput{Action: "ssh_list_forwards"}, mutating: false},
		{name: "http_default_get", in: ActionInput{Action: "http_request"}, mutating: false},
		{name: "http_head", in: ActionInput{Action: "http_request", Method: "head"}, mutating: false},
		{name: "http_options_disallowed", in: ActionInput{Action: "http_request", Method: "OPTIONS"}, mutating: true},
		{name: "http_options_allowed", in: ActionInput{Action: "http_request", Method: "OPTIONS", AllowOptions: true}, mutating: false},
		{name: "http_post", in: ActionInput{Action: "http_request", Method: "POST"}, mutating: true},
		{name: "sql_select", in: ActionInput{Action: "sql_query", Query: "SELECT 1"}, mutating: false},
		{name: "sql_update", in: ActionInput{Action: "sql_query", Query: "UPDATE t SET a = 1"}, mutating: true},
		{name: "ssh_exec_uptime", in: ActionInput{Action: "ssh_exec", Command: "uptime"}, mutating: false},
		{name: "ssh_exec_restart", in: ActionInput{Action: "ssh_exec", Command: "systemctl restart app"}, mutating: true},
		{name: "ssh_read_file_safe", in: ActionInput{Action: "ssh_read_file", Path: "/var/log/app.log"}, mutating: false},
		{name: "ssh_read_file_secret", in: ActionInput{Action: "ssh_read_file", Path: "/etc/shadow"}, mutating: true},
		{name: "ssh_read_file_traversal", in: ActionInput{Action: "ssh_read_file", Path: "/var/log/../etc/passwd"}, mutating: true},
		{name: "ssh_forward_port", in: ActionInput{Action: "ssh_forward_port"}, mutating: true},
		{name: "ssh_stop_forward", in: ActionInput{Action: "ssh_stop_forward"}, mutating: true},
		{name: "unknown_action_fail_closed", in: ActionInput{Action: "unknown_op"}, mutating: true},
	}

	for _, tc := range tests {
		if got := IsMutatingAction(tc.in); got != tc.mutating {
			t.Errorf("%s: IsMutatingAction(%+v) = %v, want %v", tc.name, tc.in, got, tc.mutating)
		}
	}
}
