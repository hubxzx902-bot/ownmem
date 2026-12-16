package verblore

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

func TestWriteBindingPrefixAndScratch(t *testing.T) {
	s := testStore(t, nil)
	if _, err := s.capture(Capture{Project: "ivk", Title: "已有项目", Text: "ivk 历史记录"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{Project: "Verblore", Title: "记忆库", Text: "Verblore 历史记录"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.capture(Capture{Project: "ai", Title: "短名项目", Text: "短名不误伤前缀"}); err != nil {
		t.Fatal(err)
	}

	root, _ := filepath.EvalSymlinks(t.TempDir())
	for _, dir := range []string{"ivk-Gemini-20261202-173651", "verblore_worktree", "new-chat", "ai-notes", "brand-new"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}

	// Prefix matches existing project "ivk".
	w, bound := s.writeBinding(filepath.Join(root, "ivk-Gemini-20261202-173651"))
	if bound || w.Project != "ivk" || w.Root != filepath.Join(root, "ivk-Gemini-20261202-173651") {
		t.Fatalf("expected prefix merge into ivk, got %+v bound=%v", w, bound)
	}
	// Case-insensitive prefix with underscore matches "Verblore".
	w, bound = s.writeBinding(filepath.Join(root, "verblore_worktree"))
	if bound || w.Project != "Verblore" {
		t.Fatalf("expected prefix merge into Verblore, got %+v bound=%v", w, bound)
	}
	// Scratch directory "new-chat" falls back to 未分类 without creating a workspace binding root.
	w, bound = s.writeBinding(filepath.Join(root, "new-chat"))
	if bound || w.Project != defaultProject || w.Root != "" {
		t.Fatalf("expected scratch workspace fallback, got %+v bound=%v", w, bound)
	}
	// Short 2-char ASCII project name "ai" does not swallow "ai-notes".
	w, bound = s.writeBinding(filepath.Join(root, "ai-notes"))
	if bound || w.Project != "ai-notes" {
		t.Fatalf("expected short name not to swallow ai-notes, got %+v bound=%v", w, bound)
	}
	// Unrelated directory keeps its own name.
	w, bound = s.writeBinding(filepath.Join(root, "brand-new"))
	if bound || w.Project != "brand-new" {
		t.Fatalf("expected brand-new project, got %+v bound=%v", w, bound)
	}
}
