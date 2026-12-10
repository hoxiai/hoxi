package gateway

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/orchestration"
)

func TestConvoySessionsCanIsolatePlanWithNestedGitRepos(t *testing.T) {
	repo := t.TempDir()
	convoyTestGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", ".")
	convoyTestGit(t, repo, "commit", "-q", "-m", "base")

	for _, rel := range []string{
		"client",
		"work",
		filepath.Join("site", "themes", "storefront"),
		filepath.Join("modules", "team", "apps", "editor"),
	} {
		sub := filepath.Join(repo, rel)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		convoyTestGit(t, sub, "init", "-q", "-b", "main")
	}

	backend := convoySessions{}
	cases := []struct {
		name string
		req  orchestration.PlanRequest
		want bool
	}{
		{
			name: "README doc mention of nested path keeps isolation",
			req: orchestration.PlanRequest{
				Directory: repo,
				Title:     "Document client/lib/ architecture",
				Tasks: []orchestration.TaskSpec{
					{
						ID:          "docs",
						Prompt:      "Document the `client/lib/` layout and `./work` commands in README.md",
						TargetPaths: []string{"README.md"},
					},
					{
						ID:          "server",
						Prompt:      "Read client/lib/api.dart for schema reference and update main.go",
						TargetPaths: []string{"main.go"},
					},
				},
			},
			want: true,
		},
		{
			name: "prose mention without explicit target fields keeps isolation",
			req: orchestration.PlanRequest{
				Directory: repo,
				Tasks:     []orchestration.TaskSpec{{ID: "a", Prompt: "Explain how client/lib/main.dart calls the API in docs/notes.md"}},
			},
			want: true,
		},
		{
			name: "explicit targetPath inside single-segment nested repo disables isolation",
			req: orchestration.PlanRequest{
				Directory: repo,
				Tasks: []orchestration.TaskSpec{{
					ID:          "a",
					Prompt:      "Fix routing",
					TargetPaths: []string{"client/lib/main.dart"},
				}},
			},
			want: false,
		},
		{
			name: "explicit dot-slash directory pointing to nested repo disables isolation",
			req: orchestration.PlanRequest{
				Directory: repo,
				Tasks: []orchestration.TaskSpec{{
					ID:        "a",
					Prompt:    "Run checks",
					Directory: "./work",
				}},
			},
			want: false,
		},
		{
			name: "explicit multi-segment nested repo disables isolation",
			req: orchestration.PlanRequest{
				Directory: repo,
				Tasks: []orchestration.TaskSpec{{
					ID:          "a",
					Prompt:      "Refactor header",
					TargetPaths: []string{"site/themes/storefront/Header.tsx"},
				}},
			},
			want: false,
		},
		{
			name: "prefix-similar multi-segment sibling stays isolated",
			req: orchestration.PlanRequest{
				Directory: repo,
				Tasks: []orchestration.TaskSpec{{
					ID:          "a",
					Prompt:      "Refactor header",
					TargetPaths: []string{"site/themes/storefront-v2/Header.tsx"},
				}},
			},
			want: true,
		},
		{
			name: "explicit absolute path to nested repo disables isolation",
			req: orchestration.PlanRequest{
				Directory: repo,
				Tasks: []orchestration.TaskSpec{{
					ID:        "a",
					Prompt:    "Modify client",
					Directory: filepath.Join(repo, "client"),
				}},
			},
			want: false,
		},
		{
			name: "four-level deep standalone nested repo disables isolation",
			req: orchestration.PlanRequest{
				Directory: repo,
				Tasks: []orchestration.TaskSpec{{
					ID:          "deep",
					Prompt:      "Edit modules/team/apps/editor/entry.txt",
					TargetPaths: []string{"modules/team/apps/editor/entry.txt"},
				}},
			},
			want: false,
		},
		{
			name: "relative targetPath under task Directory pointing to deep nested repo disables isolation",
			req: orchestration.PlanRequest{
				Directory: repo,
				Tasks: []orchestration.TaskSpec{{
					ID:          "deep-rel",
					Prompt:      "Edit editor entry",
					Directory:   "modules/team/apps",
					TargetPaths: []string{"editor/entry.txt"},
				}},
			},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := backend.CanIsolatePlan(tc.req); got != tc.want {
			t.Errorf("%s: CanIsolatePlan = %v, want %v", tc.name, got, tc.want)
		}
	}
}
