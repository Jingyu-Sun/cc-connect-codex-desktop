package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type projectChatTestAgent struct {
	projects []AgentProjectInfo
	chats    map[string][]AgentChatInfo

	mu          sync.Mutex
	lastResume  string
	generatedID int
}

type restoringProjectChatAgent struct {
	*projectChatTestAgent
	live *projectChatTestSession
}

func (a *restoringProjectChatAgent) StartSession(_ context.Context, sessionID string) (AgentSession, error) {
	a.mu.Lock()
	a.lastResume = sessionID
	a.mu.Unlock()
	if a.live == nil {
		a.live = &projectChatTestSession{id: sessionID, events: make(chan Event, 8), alive: true}
	}
	return a.live, nil
}

func (a *restoringProjectChatAgent) ShouldObserveBoundChat() bool { return true }
func (a *restoringProjectChatAgent) ValidateSessionID(_ context.Context, sessionID string) bool {
	return sessionID == "chat-01"
}

type restoringProjectChatPlatform struct{ *stubPlatformEngine }

func (p *restoringProjectChatPlatform) ReconstructReplyCtx(sessionKey string) (any, error) {
	if sessionKey == "" {
		return nil, fmt.Errorf("empty session key")
	}
	return "restored:" + sessionKey, nil
}

func (a *projectChatTestAgent) Name() string { return "project-chat-test" }

func (a *projectChatTestAgent) StartSession(_ context.Context, sessionID string) (AgentSession, error) {
	a.mu.Lock()
	a.lastResume = sessionID
	if sessionID == "" {
		a.generatedID++
		sessionID = fmt.Sprintf("generated-chat-%d", a.generatedID)
	}
	a.mu.Unlock()
	return &projectChatTestSession{id: sessionID, events: make(chan Event, 8), alive: true}, nil
}

func (a *projectChatTestAgent) ListSessions(_ context.Context) ([]AgentSessionInfo, error) {
	var sessions []AgentSessionInfo
	for _, chats := range a.chats {
		for _, chat := range chats {
			sessions = append(sessions, AgentSessionInfo{
				ID:         chat.ID,
				Summary:    chat.Title,
				ModifiedAt: chat.ModifiedAt,
			})
		}
	}
	return sessions, nil
}

func (a *projectChatTestAgent) ListProjects(_ context.Context) ([]AgentProjectInfo, error) {
	return append([]AgentProjectInfo(nil), a.projects...), nil
}

func (a *projectChatTestAgent) ListProjectChats(_ context.Context, rootPath string) ([]AgentChatInfo, error) {
	return append([]AgentChatInfo(nil), a.chats[rootPath]...), nil
}

func (a *projectChatTestAgent) Stop() error { return nil }

func (a *projectChatTestAgent) resumedID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastResume
}

type projectChatTestSession struct {
	id     string
	events chan Event
	alive  bool
	mu     sync.Mutex
	close  sync.Once
}

func (s *projectChatTestSession) Send(prompt, _ string, _ []ImageAttachment, _ []FileAttachment) error {
	s.mu.Lock()
	s.alive = true
	s.mu.Unlock()
	s.events <- Event{Type: EventText, Content: "continued:" + prompt, SessionID: s.id}
	s.events <- Event{Type: EventResult, Content: "continued:" + prompt, SessionID: s.id, Done: true}
	return nil
}

func (s *projectChatTestSession) RespondPermission(_ string, _ PermissionResult) error { return nil }
func (s *projectChatTestSession) Events() <-chan Event                                 { return s.events }
func (s *projectChatTestSession) CurrentSessionID() string                             { return s.id }
func (s *projectChatTestSession) Alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.alive
}
func (s *projectChatTestSession) Close() error {
	s.mu.Lock()
	s.alive = false
	s.mu.Unlock()
	s.close.Do(func() { close(s.events) })
	return nil
}

func TestMatchAgentProjectAndChat(t *testing.T) {
	projects := []AgentProjectInfo{
		{ID: "project-a", Name: "Alpha", RootPath: "/tmp/a"},
		{ID: "project-b", Name: "Beta Project", RootPath: "/tmp/b"},
	}
	if got := matchAgentProject(projects, "2"); got == nil || got.ID != "project-b" {
		t.Fatalf("numeric project match = %+v", got)
	}
	if got := matchAgentProject(projects, "beta"); got == nil || got.ID != "project-b" {
		t.Fatalf("name project match = %+v", got)
	}

	chats := []AgentChatInfo{
		{ID: "01abcdef", Title: "First chat"},
		{ID: "02abcdef", Title: "Portfolio analysis"},
	}
	if got := matchAgentChat(chats, "02ab"); got == nil || got.ID != "02abcdef" {
		t.Fatalf("id-prefix chat match = %+v", got)
	}
	if got := matchAgentChat(chats, "portfolio"); got == nil || got.ID != "02abcdef" {
		t.Fatalf("title chat match = %+v", got)
	}
}

func TestPageWindowKeepsNewestFirstPageAccessible(t *testing.T) {
	page, start, end, totalPages := pageWindow(45, 1)
	if page != 1 || start != 0 || end != 20 || totalPages != 3 {
		t.Fatalf("page 1 window = (%d,%d,%d,%d)", page, start, end, totalPages)
	}
	page, start, end, totalPages = pageWindow(45, 99)
	if page != 3 || start != 40 || end != 45 || totalPages != 3 {
		t.Fatalf("last page window = (%d,%d,%d,%d)", page, start, end, totalPages)
	}
}

func TestProjectChatCardsExposeStableFeishuActionsAndPagination(t *testing.T) {
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "ai-trader")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create project root: %v", err)
	}
	agent, _ := newProjectChatTestData(root, 25)
	storeDir := t.TempDir()
	engine := NewEngine("test", agent, nil, filepath.Join(storeDir, "sessions.json"), LangChinese)
	engine.SetMultiWorkspace(baseDir, filepath.Join(storeDir, "bindings.json"))
	defer engine.Stop()

	projectCard, err := engine.renderProjectListCard("test:channel:user", 1)
	if err != nil {
		t.Fatalf("renderProjectListCard: %v", err)
	}
	projectItems := cardListItems(projectCard)
	if len(projectItems) != 1 || projectItems[0].BtnValue != "cmd:/project select 1" {
		t.Fatalf("project card items = %+v", projectItems)
	}

	engine.workspaceBindings.Bind("project:test", "test:channel", "channel", root)
	workspace := engine.workspacePool.GetOrCreate(normalizeWorkspacePath(root))
	workspace.mu.Lock()
	workspace.agent = agent
	workspace.sessions = NewSessionManager(filepath.Join(storeDir, "workspace-sessions.json"))
	workspace.mu.Unlock()

	chatCard, err := engine.renderChatListCard("test:channel:user", 1)
	if err != nil {
		t.Fatalf("renderChatListCard: %v", err)
	}
	chatItems := cardListItems(chatCard)
	if len(chatItems) != 20 {
		t.Fatalf("chat card has %d list items, want 20", len(chatItems))
	}
	if chatItems[0].BtnValue != "cmd:/chat bind chat-01" {
		t.Fatalf("first chat action = %q", chatItems[0].BtnValue)
	}
	values := cardButtonValues(chatCard)
	if !stringSliceContains(values, "cmd:/chat new") || !stringSliceContains(values, "nav:/chat list 2") {
		t.Fatalf("chat card actions = %v", values)
	}
}

func TestBoundChatObserverRestoresAfterRestartAndPinsWorkspace(t *testing.T) {
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "ai-trader")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create project root: %v", err)
	}
	baseAgent, _ := newProjectChatTestData(root, 1)
	agent := &restoringProjectChatAgent{projectChatTestAgent: baseAgent}
	platform := &restoringProjectChatPlatform{stubPlatformEngine: &stubPlatformEngine{n: "test"}}
	storeDir := t.TempDir()
	engine := NewEngine("test", agent, []Platform{platform}, filepath.Join(storeDir, "sessions.json"), LangChinese)
	engine.SetMultiWorkspace(baseDir, filepath.Join(storeDir, "bindings.json"))
	defer engine.Stop()

	sessionKey := "test:channel:user"
	engine.workspaceBindings.Bind("project:test", "test:channel", "channel", root)
	workspace := engine.workspacePool.GetOrCreate(normalizeWorkspacePath(root))
	workspaceSessions := NewSessionManager(filepath.Join(storeDir, "workspace-sessions.json"))
	workspaceSessions.SwitchToAgentSession(sessionKey, "chat-01", agent.Name(), "Conversation 01")
	workspace.mu.Lock()
	workspace.agent = agent
	workspace.sessions = workspaceSessions
	workspace.mu.Unlock()

	engine.restoreBoundChatObservers(platform)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if agent.resumedID() == "chat-01" && workspace.HasActiveTurn() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := agent.resumedID(); got != "chat-01" {
		t.Fatalf("restored agent session = %q, want chat-01", got)
	}
	if !workspace.HasActiveTurn() {
		t.Fatal("bound Desktop observer did not pin workspace against idle reaping")
	}

	engine.SetWorkspaceIdleTimeout(time.Nanosecond)
	time.Sleep(time.Millisecond)
	engine.reapIdleWorkspaces()
	if engine.workspacePool.Get(normalizeWorkspacePath(root)) == nil {
		t.Fatal("idle reaper removed workspace with active bound-chat observer")
	}

	agent.live.events <- Event{Type: EventText, Content: "desktop reply"}
	agent.live.events <- Event{Type: EventResult, SessionID: "chat-01", Done: true}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sent := platform.getSent(); len(sent) > 0 && strings.Contains(sent[len(sent)-1], "desktop reply") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("restored observer did not relay Desktop reply: %v", platform.getSent())
}

func cardListItems(card *Card) []CardListItem {
	var items []CardListItem
	for _, element := range card.Elements {
		if item, ok := element.(CardListItem); ok {
			items = append(items, item)
		}
	}
	return items
}

func cardButtonValues(card *Card) []string {
	var values []string
	for _, element := range card.Elements {
		if actions, ok := element.(CardActions); ok {
			for _, button := range actions.Buttons {
				values = append(values, button.Value)
			}
		}
	}
	return values
}

func newProjectChatTestData(root string, count int) (*projectChatTestAgent, []AgentChatInfo) {
	chats := make([]AgentChatInfo, 0, count)
	for i := 0; i < count; i++ {
		chats = append(chats, AgentChatInfo{
			ID:         fmt.Sprintf("chat-%02d", i+1),
			Title:      fmt.Sprintf("Conversation %02d", i+1),
			RootPath:   root,
			ModifiedAt: time.Unix(int64(10_000-i), 0),
		})
	}
	agent := &projectChatTestAgent{
		projects: []AgentProjectInfo{{
			ID:         "project-ai-trader",
			Name:       "ai-trader",
			RootPath:   root,
			ChatCount:  count,
			ModifiedAt: chats[0].ModifiedAt,
		}},
		chats: map[string][]AgentChatInfo{root: chats},
	}
	return agent, chats
}
