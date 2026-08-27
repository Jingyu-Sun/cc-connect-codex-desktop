package codex

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopIndex_CWDGroupingMatchesVisibleDesktopChats(t *testing.T) {
	codexHome := t.TempDir()
	db := createDesktopIndexTestDB(t, filepath.Join(codexHome, "state_5.sqlite"), false)

	insertThread := func(id, cwd, source, threadSource, title string, updated int64, archived int) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO threads
			(id, cwd, source, thread_source, title, name, first_user_message,
			 created_at, updated_at, recency_at, archived)
			 VALUES (?, ?, ?, ?, ?, '', '', ?, ?, ?, ?)`,
			id, cwd, source, threadSource, title, updated-10, updated, updated, archived); err != nil {
			t.Fatalf("insert thread %s: %v", id, err)
		}
	}

	root := filepath.Join(t.TempDir(), "ai-trader")
	insertThread("desktop-new", root, "vscode", "user", "分析黄金基金相关性", 300, 0)
	insertThread("desktop-old", root, "vscode", "user", "研究Codex辅助稳健投资", 100, 0)
	insertThread("desktop-legacy", root, "vscode", "", "旧版桌面对话", 200, 0)
	insertThread("feishu-exec", root, "exec", "user", "飞书执行记录", 400, 0)
	insertThread("subagent", root, `{"subagent":{"other":"guardian"}}`, "subagent", "内部子代理", 500, 0)
	insertThread("archived", root, "vscode", "user", "已归档", 600, 1)
	insertThread("other-project", filepath.Join(t.TempDir(), "other"), "vscode", "user", "另一个项目", 50, 0)
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	agent := &Agent{codexHome: codexHome}
	projects, err := agent.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("ListProjects returned %d projects, want 2: %+v", len(projects), projects)
	}
	if projects[0].RootPath != root || projects[0].ChatCount != 3 {
		t.Fatalf("first project = %+v, want root %q with 3 chats", projects[0], root)
	}

	chats, err := agent.ListProjectChats(context.Background(), root)
	if err != nil {
		t.Fatalf("ListProjectChats: %v", err)
	}
	if len(chats) != 3 {
		t.Fatalf("ListProjectChats returned %d chats, want 3: %+v", len(chats), chats)
	}
	if chats[0].ID != "desktop-new" || chats[1].ID != "desktop-legacy" || chats[2].ID != "desktop-old" {
		t.Fatalf("chat order/visibility = %#v", []string{chats[0].ID, chats[1].ID, chats[2].ID})
	}
}

func TestDesktopIndex_PrefersPersistedProjectsAndRoots(t *testing.T) {
	codexHome := t.TempDir()
	db := createDesktopIndexTestDB(t, filepath.Join(codexHome, "state_5.sqlite"), true)
	root := filepath.Join(t.TempDir(), "persisted-root")
	if _, err := db.Exec(`INSERT INTO projects
		(id, name, metadata, position, created_at_ms, updated_at_ms)
		VALUES ('project-1', '桌面项目名', '{}', 0, 1, 2)`); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO project_roots(project_id, position, path)
		VALUES ('project-1', 0, ?)`, root); err != nil {
		t.Fatalf("insert root: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO threads
		(id, cwd, source, thread_source, title, name, first_user_message,
		 created_at, updated_at, recency_at, archived)
		VALUES ('chat-1', ?, 'vscode', 'user', '对话一', '', '', 10, 20, 20, 0)`, root); err != nil {
		t.Fatalf("insert chat: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	agent := &Agent{codexHome: codexHome}
	projects, err := agent.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("ListProjects returned %d, want 1", len(projects))
	}
	got := projects[0]
	if got.ID != "project-1" || got.Name != "桌面项目名" || got.RootPath != root || got.ChatCount != 1 {
		t.Fatalf("persisted project = %+v", got)
	}
}

func TestDesktopIndex_UsesDesktopSidebarNamesAndUnifiedOrder(t *testing.T) {
	codexHome := t.TempDir()
	db := createDesktopIndexTestDB(t, filepath.Join(codexHome, "state_5.sqlite"), false)
	localRoot := filepath.Join(t.TempDir(), "ai-trader")
	localSecondRoot := filepath.Join(t.TempDir(), "ai-trader-research")
	chatGPTProjectID := "g-p-visible"
	chatGPTRoot := filepath.Join(codexHome, ".chatgpt-projects", chatGPTProjectID)
	for _, row := range []struct {
		id, cwd, title string
	}{
		{id: "chat-local", cwd: localRoot, title: "Local chat"},
		{id: "chat-local-second", cwd: localSecondRoot, title: "Second root chat"},
		{id: "chat-gpt", cwd: chatGPTRoot, title: "分析YouTube偏好并生成日报"},
	} {
		if _, err := db.Exec(`INSERT INTO threads
			(id, cwd, source, thread_source, title, created_at, updated_at, rollout_path)
			VALUES (?, ?, 'vscode', 'user', ?, 10, 20, '/tmp/rollout.jsonl')`, row.id, row.cwd, row.title); err != nil {
			t.Fatalf("insert %s: %v", row.id, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	state := codexGlobalState{
		LocalProjects: map[string]codexGlobalProject{
			"local-ai": {ID: "local-ai", Name: "ai-trader", RootPaths: []string{localRoot, localSecondRoot}, UpdatedAt: 1000},
			chatGPTProjectID: {
				ID: chatGPTProjectID, Name: "yt preference analysis",
				RootPaths: []string{chatGPTRoot}, UpdatedAt: 2000,
			},
			"not-in-sidebar": {ID: "not-in-sidebar", Name: "hidden", RootPaths: []string{t.TempDir()}},
		},
	}
	state.ElectronState.UnifiedProjectOrder = []string{
		"chatgpt:project:" + chatGPTProjectID,
		"codex:project:local-ai",
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal sidebar state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, ".codex-global-state.json"), data, 0o600); err != nil {
		t.Fatalf("write sidebar state: %v", err)
	}

	agent := &Agent{codexHome: codexHome}
	projects, err := agent.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 3 {
		t.Fatalf("ListProjects returned %d, want ordered projects plus the omitted project: %+v", len(projects), projects)
	}
	if projects[0].ID != chatGPTProjectID || projects[0].Name != "yt preference analysis" || projects[0].RootPath != chatGPTRoot || projects[0].ChatCount != 1 {
		t.Fatalf("first sidebar project = %+v", projects[0])
	}
	if projects[1].ID != "local-ai" || projects[1].Name != "ai-trader" || projects[1].ChatCount != 2 || len(projects[1].RootPaths) != 2 {
		t.Fatalf("second sidebar project = %+v", projects[1])
	}
	if projects[2].ID != "not-in-sidebar" {
		t.Fatalf("unordered sidebar project was not appended: %+v", projects)
	}
	chats, err := agent.ListProjectChats(context.Background(), localRoot)
	if err != nil {
		t.Fatalf("ListProjectChats for multi-root project: %v", err)
	}
	if len(chats) != 2 || chats[0].ID != "chat-local" || chats[1].ID != "chat-local-second" {
		t.Fatalf("multi-root chats = %+v", chats)
	}
	exactChats, err := agent.ListProjectChatsForProject(context.Background(), projects[1])
	if err != nil {
		t.Fatalf("ListProjectChatsForProject: %v", err)
	}
	for _, chat := range exactChats {
		if chat.ProjectID != "local-ai" {
			t.Fatalf("exact project chat lost project identity: %+v", chat)
		}
	}
}

func createDesktopIndexTestDB(t *testing.T, path string, withProjects bool) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE threads (
		id TEXT PRIMARY KEY,
		cwd TEXT NOT NULL,
		source TEXT NOT NULL,
		thread_source TEXT,
		title TEXT NOT NULL DEFAULT '',
		name TEXT,
		first_user_message TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		recency_at INTEGER,
		rollout_path TEXT,
		archived INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		t.Fatalf("create threads: %v", err)
	}
	if withProjects {
		if _, err := db.Exec(`CREATE TABLE projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			metadata TEXT NOT NULL DEFAULT '{}',
			position INTEGER NOT NULL,
			created_at_ms INTEGER NOT NULL,
			updated_at_ms INTEGER NOT NULL
		)`); err != nil {
			t.Fatalf("create projects: %v", err)
		}
		if _, err := db.Exec(`CREATE TABLE project_roots (
			project_id TEXT NOT NULL,
			position INTEGER NOT NULL,
			path TEXT NOT NULL,
			PRIMARY KEY (project_id, position)
		)`); err != nil {
			t.Fatalf("create project_roots: %v", err)
		}
	}
	return db
}

func TestDesktopValidateSessionIDRequiresVisibleChatInCurrentProject(t *testing.T) {
	codexHome := t.TempDir()
	db := createDesktopIndexTestDB(t, filepath.Join(codexHome, "state_5.sqlite"), false)
	root := filepath.Join(t.TempDir(), "project-a")
	siblingRoot := filepath.Join(t.TempDir(), "project-a-docs")
	otherRoot := filepath.Join(t.TempDir(), "project-b")
	for _, row := range []struct {
		id, cwd, source string
	}{
		{id: "desktop-current", cwd: root, source: "vscode"},
		{id: "desktop-sibling", cwd: siblingRoot, source: "vscode"},
		{id: "desktop-other", cwd: otherRoot, source: "vscode"},
		{id: "exec-current", cwd: root, source: "exec"},
	} {
		if _, err := db.Exec(`INSERT INTO threads
			(id, cwd, source, thread_source, title, created_at, updated_at, rollout_path)
			VALUES (?, ?, ?, 'user', 'test', 1, 2, '/tmp/rollout.jsonl')`, row.id, row.cwd, row.source); err != nil {
			t.Fatalf("insert %s: %v", row.id, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	stateData, err := json.Marshal(codexGlobalState{LocalProjects: map[string]codexGlobalProject{
		"project-a": {ID: "project-a", RootPaths: []string{root, siblingRoot}},
		"project-b": {ID: "project-b", RootPaths: []string{otherRoot}},
	}})
	if err != nil {
		t.Fatalf("marshal global state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, ".codex-global-state.json"), stateData, 0o600); err != nil {
		t.Fatalf("write global state: %v", err)
	}

	agent := &Agent{backend: "desktop", codexHome: codexHome, workDir: root}
	if !agent.ValidateSessionID(context.Background(), "desktop-current") {
		t.Fatal("current project's visible Desktop chat should validate")
	}
	if !agent.ValidateSessionID(context.Background(), "desktop-sibling") {
		t.Fatal("same Desktop project's secondary-root chat should validate")
	}
	for _, id := range []string{"desktop-other", "exec-current", "missing"} {
		if agent.ValidateSessionID(context.Background(), id) {
			t.Fatalf("%s unexpectedly validated for Desktop project", id)
		}
	}
	if !(&Agent{backend: "exec"}).ValidateSessionID(context.Background(), "legacy") {
		t.Fatal("non-Desktop backends should retain historical validation behaviour")
	}
}
