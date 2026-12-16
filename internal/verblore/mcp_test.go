package verblore

import (
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPSaveProjects(t *testing.T) {
	s := testStore(t, nil)
	server := httptest.NewServer(s.mcpHandler("http://localhost", "Codex"))
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: server.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	for _, tc := range []struct {
		text string
		args map[string]any
		want string
	}{
		{"新项目", map[string]any{"proj": " 旅行 "}, "旅行"},
		{"已有项目", map[string]any{"project": "旅行"}, "旅行"},
		{"省略项目", map[string]any{}, "未分类"},
		{"空白项目", map[string]any{"proj": "  ", "project": ""}, "未分类"},
		{"冲突项目", map[string]any{"proj": "甲", "project": "乙"}, ""},
	} {
		t.Run(tc.text, func(t *testing.T) {
			tc.args["title"], tc.args["text"] = tc.text, tc.text
			out, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_save", Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if !out.IsError {
					t.Fatal("expected conflict")
				}
				return
			}
			if out.IsError {
				t.Fatal(out.Content)
			}
			var got string
			if err := s.db.QueryRow("SELECT project FROM memories WHERE title=?", tc.text).Scan(&got); err != nil || got != tc.want {
				t.Fatalf("project=%q want %q err=%v", got, tc.want, err)
			}
		})
	}
	projects, err := s.projectList()
	if err != nil || len(projects) != 2 || projects[0].Count != 2 || projects[1].Count != 2 {
		t.Fatalf("projects=%v err=%v", projects, err)
	}
}
