package ownmem

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteBinding(t *testing.T) {
	s := testStore(t, nil)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "fixture")
	sub := filepath.Join(repo, "nested")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	check := func(dir, project string, bound bool) {
		t.Helper()
		w, ok := s.writeBinding(dir)
		if ok != bound || w.Project != project || w.Capture == bound {
			t.Fatalf("binding=%+v bound=%v", w, ok)
		}
	}
	check("", "未分类", false)
	check(sub, "nested", false)
	if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: ignored"), 0600); err != nil {
		t.Fatal(err)
	}
	check(sub, "fixture", false)
	if err := s.bind(Binding{Root: repo, Project: "custom"}); err != nil {
		t.Fatal(err)
	}
	check(sub, "custom", true)
}

func TestStdioWorkspace(t *testing.T) {
	raw := []byte(`{"id":9007199254740993,"method":"tools/call","params":{"name":"memory_save","arguments":{"text":"hello"}}}`)
	line := withWorkspace(raw, "/work/project")
	var req struct {
		ID     int64
		Params struct{ Arguments saveInput }
	}
	if json.Unmarshal(line, &req) != nil || req.ID != 9007199254740993 || req.Params.Arguments.Workspace != "/work/project" || string(withWorkspace(line, "/other")) != string(line) {
		t.Fatal(string(line))
	}
}
