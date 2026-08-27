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
	projects     []AgentProjectInfo
	chats        map[string][]AgentChatInfo
	history      map[string][]HistoryEntry
	historyCache map[string][]HistoryEntry
	running      bool
	historyCalls int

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

type chatCardRefreshPlatform struct {
	*stubPlatformEngine
	cards chan *Card
}

func (p *chatCardRefreshPlatform) RefreshCard(_ context.Context, _ string, card *Card) error {
	p.cards <- card
	return nil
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

func (a *projectChatTestAgent) GetProjectChatHistoryPage(_ context.Context, chatID string, page, pageSize int, refresh bool) (AgentChatHistoryPage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.historyCalls++
	if a.historyCache == nil {
		a.historyCache = make(map[string][]HistoryEntry)
	}
	entries, cached := a.historyCache[chatID]
	if refresh || !cached {
		entries = append([]HistoryEntry(nil), a.history[chatID]...)
		a.historyCache[chatID] = entries
	}
	totalPages := 0
	if len(entries) > 0 {
		totalPages = (len(entries) + pageSize - 1) / pageSize
	}
	if page <= 0 || page > totalPages {
		page = totalPages
	}
	var selected []HistoryEntry
	if page > 0 {
		start := (page - 1) * pageSize
		end := start + pageSize
		if end > len(entries) {
			end = len(entries)
		}
		selected = append(selected, entries[start:end]...)
	}
	return AgentChatHistoryPage{
		Entries: selected, Page: page, TotalPages: totalPages,
		TotalEntries: len(entries), Running: a.running, UpdatedAt: time.Unix(20_000, 0),
	}, nil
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
	if page != 1 || start != 0 || end != 10 || totalPages != 5 {
		t.Fatalf("page 1 window = (%d,%d,%d,%d)", page, start, end, totalPages)
	}
	page, start, end, totalPages = pageWindow(45, 99)
	if page != 5 || start != 40 || end != 45 || totalPages != 5 {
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
	for i := 2; i <= 25; i++ {
		agent.projects = append(agent.projects, AgentProjectInfo{
			ID:         fmt.Sprintf("project-%02d", i),
			Name:       fmt.Sprintf("Project %02d", i),
			RootPath:   filepath.Join(baseDir, fmt.Sprintf("project-%02d", i)),
			ModifiedAt: time.Unix(int64(10_000-i), 0),
		})
	}
	storeDir := t.TempDir()
	engine := NewEngine("test", agent, nil, filepath.Join(storeDir, "sessions.json"), LangChinese)
	engine.SetMultiWorkspace(baseDir, filepath.Join(storeDir, "bindings.json"))
	defer engine.Stop()

	projectCard, err := engine.renderProjectListCard("test:channel:user", 1)
	if err != nil {
		t.Fatalf("renderProjectListCard: %v", err)
	}
	projectItems := cardListItems(projectCard)
	if len(projectItems) != 10 || projectItems[0].BtnValue != "cmd:/project select 1" {
		t.Fatalf("project card items = %+v", projectItems)
	}
	if projectItems[0].Extra["refresh_action"] != "nav:/project list 1" {
		t.Fatalf("project selection does not refresh its source card: %+v", projectItems[0].Extra)
	}
	projectActions := cardActionRows(projectCard)
	if len(projectActions) < 2 || len(projectActions[0].Buttons) != 3 || projectActions[0].Buttons[1].Text != "1/3" || !projectActions[0].Buttons[1].Disabled {
		t.Fatalf("project pagination row = %+v", projectActions)
	}
	if projectCard.Header == nil || strings.Contains(projectCard.Header.Title, "1/3") {
		t.Fatalf("project header should not contain pagination: %+v", projectCard.Header)
	}
	if button, ok := cardButtonByText(projectCard, "对话列表"); !ok || !button.Disabled {
		t.Fatalf("project chat-list button before selection = %+v, found=%v", button, ok)
	}
	if button, ok := cardButtonByText(projectCard, "← 返回帮助"); !ok || button.Value != "nav:/help" {
		t.Fatalf("project back button = %+v, found=%v", button, ok)
	}
	pageThreeRoot := agent.projects[20].RootPath
	if err := os.MkdirAll(pageThreeRoot, 0o755); err != nil {
		t.Fatalf("create page-three project root: %v", err)
	}
	engine.workspaceBindings.Bind("project:test", "test:channel", "channel", pageThreeRoot)
	if button := engine.chatListBackButton("test:channel:user"); button.Value != "nav:/project list 3" {
		t.Fatalf("chat back button did not retain selected project page: %+v", button)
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
	if len(chatItems) != 10 {
		t.Fatalf("chat card has %d list items, want 10", len(chatItems))
	}
	if chatItems[0].BtnValue != "cmd:/chat bind chat-01" {
		t.Fatalf("first chat action = %q", chatItems[0].BtnValue)
	}
	chatActions := cardActionRows(chatCard)
	if len(chatActions) < 2 || len(chatActions[0].Buttons) != 3 || chatActions[0].Buttons[1].Text != "1/3" || !chatActions[0].Buttons[1].Disabled {
		t.Fatalf("chat pagination row = %+v", chatActions)
	}
	if chatCard.Header == nil || strings.Contains(chatCard.Header.Title, "1/3") {
		t.Fatalf("chat header should not contain pagination: %+v", chatCard.Header)
	}
	if chatItems[0].Extra["refresh_action"] != "nav:/chat list 1" {
		t.Fatalf("chat binding does not refresh its source card: %+v", chatItems[0].Extra)
	}
	values := cardButtonValues(chatCard)
	if !stringSliceContains(values, "cmd:/chat new") || !stringSliceContains(values, "nav:/chat list 2") || !stringSliceContains(values, "nav:/project list 1") {
		t.Fatalf("chat card actions = %v", values)
	}
	if button, ok := cardButtonByText(chatCard, "新建对话"); !ok || button.Extra["refresh_action"] != "nav:/chat latest" {
		t.Fatalf("new-chat button does not open the new chat detail card: %+v, found=%v", button, ok)
	}
	if button, ok := cardButtonByText(chatCard, "查看"); !ok || !button.Disabled {
		t.Fatalf("chat View button before binding = %+v, found=%v", button, ok)
	}
	if button, ok := cardButtonByText(chatCard, "← 返回项目列表"); !ok || button.Value != "nav:/project list 1" {
		t.Fatalf("chat back button = %+v, found=%v", button, ok)
	}
}

func TestChatListCardNewButtonOpensComposerAndBackDiscardsEmptyChat(t *testing.T) {
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "ai-trader")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create project root: %v", err)
	}
	agent, _ := newProjectChatTestData(root, 3)
	platform := &stubCardPlatform{stubPlatformEngine: stubPlatformEngine{n: "test"}}
	storeDir := t.TempDir()
	engine := NewEngine("test", agent, []Platform{platform}, filepath.Join(storeDir, "sessions.json"), LangChinese)
	engine.SetMultiWorkspace(baseDir, filepath.Join(storeDir, "bindings.json"))
	defer engine.Stop()

	sessionKey := "test:channel:user"
	engine.workspaceBindings.Bind("project:test", "test:channel", "channel", root)
	workspace := engine.workspacePool.GetOrCreate(normalizeWorkspacePath(root))
	workspaceSessions := NewSessionManager(filepath.Join(storeDir, "workspace-sessions.json"))
	workspace.mu.Lock()
	workspace.agent = agent
	workspace.sessions = workspaceSessions
	workspace.mu.Unlock()
	previous := workspaceSessions.SwitchToAgentSession(sessionKey, "chat-01", agent.Name(), "Conversation 01")
	workspaceSessions.SwitchToAgentSession(sessionKey, "chat-03", agent.Name(), "Conversation 03")
	if _, err := workspaceSessions.SwitchSession(sessionKey, previous.ID); err != nil {
		t.Fatalf("restore older active chat before new: %v", err)
	}

	initial, err := engine.renderChatListCard(sessionKey, 1)
	if err != nil {
		t.Fatalf("render initial chat list: %v", err)
	}
	newButton, ok := cardButtonByText(initial, "新建对话")
	if !ok || newButton.Extra["refresh_action"] != "nav:/chat latest" {
		t.Fatalf("new-chat button = %+v, found=%v", newButton, ok)
	}

	engine.cmdChat(platform, &Message{
		SessionKey: sessionKey, ChannelKey: "channel", Platform: "test", ReplyCtx: "reply-context",
		FromCardAction: true, RefreshesSourceCard: true,
	}, []string{"new"})
	if sent := platform.getSent(); len(sent) != 0 {
		t.Fatalf("card-origin new chat sent redundant confirmation: %v", sent)
	}

	detail := engine.handleCardNav(newButton.Extra["refresh_action"], sessionKey)
	if detail == nil || detail.Header == nil || !strings.Contains(detail.Header.Title, "新对话") ||
		!strings.Contains(detail.RenderText(), "尚未发送第一条消息") {
		t.Fatalf("pending chat detail = %#v", detail)
	}
	inputs := cardTextInputs(detail)
	if len(inputs) != 1 || inputs[0].Disabled || inputs[0].SubmitValue != "submit:/chat message" {
		t.Fatalf("pending chat composer = %+v", inputs)
	}

	engine.cmdChat(platform, &Message{SessionKey: sessionKey, Platform: "test", ReplyCtx: "reply-context"}, []string{"current"})
	platform.mu.Lock()
	repliedCards := append([]*Card(nil), platform.repliedCards...)
	platform.mu.Unlock()
	if len(repliedCards) != 1 || len(cardTextInputs(repliedCards[0])) != 1 {
		t.Fatalf("/chat current did not open the pending chat detail card: %+v", repliedCards)
	}

	list := engine.handleCardNav("nav:/chat list 1", sessionKey)
	if list == nil || list.Header == nil || !strings.Contains(list.Header.Title, "3 个对话") {
		t.Fatalf("chat list after abandoning empty chat = %#v", list)
	}
	if items := cardListItems(list); len(items) != 3 || !strings.HasPrefix(items[0].Text, "▶") {
		t.Fatalf("chat list retained a pending row or did not restore the previous chat: %+v", items)
	}
	if got := workspaceSessions.GetOrCreateActive(sessionKey).GetAgentSessionID(); got != "chat-01" {
		t.Fatalf("active chat after abandoning empty chat = %q, want chat-01", got)
	}
	if got := len(workspaceSessions.ListSessions(sessionKey)); got != 2 {
		t.Fatalf("local session count after abandoning empty chat = %d, want 2", got)
	}
}

func TestProjectChatCardsReflectSelectionAndBindingAfterCommands(t *testing.T) {
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "ai-trader")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create project root: %v", err)
	}
	agent, _ := newProjectChatTestData(root, 12)
	platform := &stubPlatformEngine{n: "test"}
	storeDir := t.TempDir()
	engine := NewEngine("test", agent, []Platform{platform}, filepath.Join(storeDir, "sessions.json"), LangChinese)
	engine.SetMultiWorkspace(baseDir, filepath.Join(storeDir, "bindings.json"))
	defer engine.Stop()

	sessionKey := "test:channel:user"
	send := func(content string) {
		engine.ReceiveMessage(platform, &Message{
			SessionKey: sessionKey, ChannelKey: "channel", Platform: "test",
			UserID: "user", Content: content, ReplyCtx: "reply-context",
		})
	}
	send("/project select 1")

	workspace := engine.workspacePool.GetOrCreate(normalizeWorkspacePath(root))
	workspace.mu.Lock()
	workspace.agent = agent
	workspace.sessions = NewSessionManager(filepath.Join(storeDir, "workspace-sessions.json"))
	workspace.mu.Unlock()
	send("/chat bind chat-11")

	projectCard, err := engine.renderProjectListCard(sessionKey, 1)
	if err != nil {
		t.Fatalf("render selected project card: %v", err)
	}
	projectItems := cardListItems(projectCard)
	if len(projectItems) == 0 || projectItems[0].BtnType != "primary" || !strings.HasPrefix(projectItems[0].Text, "▶") {
		t.Fatalf("selected project is not highlighted: %+v", projectItems)
	}
	if button, ok := cardButtonByText(projectCard, "对话列表"); !ok || button.Disabled || button.Value != "nav:/chat list 1" {
		t.Fatalf("selected project chat-list button = %+v, found=%v", button, ok)
	}
	if navigated := engine.handleCardNav("nav:/chat list 1", sessionKey); navigated == nil || navigated.Header == nil || !strings.Contains(navigated.Header.Title, "ai-trader") {
		t.Fatalf("project card did not navigate in place to chat list: %#v", navigated)
	}

	chatCard, err := engine.renderChatListCard(sessionKey, 2)
	if err != nil {
		t.Fatalf("render bound chat card: %v", err)
	}
	chatItems := cardListItems(chatCard)
	if len(chatItems) == 0 || chatItems[0].BtnValue != "cmd:/chat bind chat-11" || chatItems[0].BtnType != "primary" || !strings.HasPrefix(chatItems[0].Text, "▶") {
		t.Fatalf("bound chat is not highlighted on refreshed page: %+v", chatItems)
	}
	if chatItems[0].Extra["refresh_action"] != "nav:/chat list 2" {
		t.Fatalf("bound chat refresh action lost its page: %+v", chatItems[0].Extra)
	}
	if button, ok := cardButtonByText(chatCard, "查看"); !ok || button.Disabled || button.Value != "nav:/chat latest" {
		t.Fatalf("bound chat View button = %+v, found=%v", button, ok)
	}
	if button, ok := cardButtonByText(chatCard, "← 返回项目列表"); !ok || button.Value != "nav:/project list 1" {
		t.Fatalf("bound chat back button = %+v, found=%v", button, ok)
	}
}

func TestCardProjectAndChatSelectionIsSilentUntilView(t *testing.T) {
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "ai-trader")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create project root: %v", err)
	}
	agent, _ := newProjectChatTestData(root, 12)
	agent.history["chat-11"] = []HistoryEntry{{
		Role: "assistant", Content: "existing reply", Timestamp: time.Unix(10_001, 0),
	}}
	platform := &stubPlatformEngine{n: "test"}
	storeDir := t.TempDir()
	engine := NewEngine("test", agent, []Platform{platform}, filepath.Join(storeDir, "sessions.json"), LangChinese)
	engine.SetMultiWorkspace(baseDir, filepath.Join(storeDir, "bindings.json"))
	defer engine.Stop()

	sessionKey := "test:channel:user"
	message := func(fromCard bool) *Message {
		return &Message{
			SessionKey: sessionKey, ChannelKey: "channel", Platform: "test",
			UserID: "user", ReplyCtx: "reply-context", FromCardAction: fromCard, RefreshesSourceCard: fromCard,
		}
	}

	engine.cmdProject(platform, message(true), []string{"select", "missing-project"})
	if sent := platform.getSent(); len(sent) != 1 {
		t.Fatalf("card project selection error was silenced: %v", sent)
	}
	platform.clearSent()

	engine.cmdProject(platform, message(true), []string{"select", "1"})
	if sent := platform.getSent(); len(sent) != 0 {
		t.Fatalf("card project selection sent redundant reply: %v", sent)
	}
	cardWithoutRefresh := message(true)
	cardWithoutRefresh.RefreshesSourceCard = false
	engine.cmdProject(platform, cardWithoutRefresh, []string{"select", "1"})
	if sent := platform.getSent(); len(sent) != 1 || !strings.Contains(sent[0], "已选择项目") {
		t.Fatalf("card selection without source refresh reply = %v", sent)
	}
	platform.clearSent()
	engine.cmdProject(platform, message(false), []string{"select", "1"})
	if sent := platform.getSent(); len(sent) != 1 || !strings.Contains(sent[0], "已选择项目") {
		t.Fatalf("typed project selection reply = %v", sent)
	}
	platform.clearSent()

	workspace := engine.workspacePool.GetOrCreate(normalizeWorkspacePath(root))
	workspace.mu.Lock()
	workspace.agent = agent
	workspace.sessions = NewSessionManager(filepath.Join(storeDir, "workspace-sessions.json"))
	workspace.mu.Unlock()

	engine.cmdChat(platform, message(true), []string{"bind", "chat-11"})
	if sent := platform.getSent(); len(sent) != 0 {
		t.Fatalf("card chat binding sent redundant history reply: %v", sent)
	}
	agent.mu.Lock()
	historyCalls := agent.historyCalls
	agent.mu.Unlock()
	if historyCalls != 0 {
		t.Fatalf("card chat binding read history before View: %d calls", historyCalls)
	}

	chatCard, err := engine.renderChatListCard(sessionKey, 2)
	if err != nil {
		t.Fatalf("render bound chat card: %v", err)
	}
	if button, ok := cardButtonByText(chatCard, "查看"); !ok || button.Disabled || button.Value != "nav:/chat latest" {
		t.Fatalf("bound chat does not expose View action: %+v, found=%v", button, ok)
	}
	if card := engine.handleCardNav("nav:/chat latest", sessionKey); card == nil || !strings.Contains(card.RenderText(), "existing reply") {
		t.Fatalf("View did not render latest chat content: %#v", card)
	}
	agent.mu.Lock()
	historyCalls = agent.historyCalls
	agent.mu.Unlock()
	if historyCalls != 1 {
		t.Fatalf("View history calls = %d, want 1", historyCalls)
	}

	engine.cmdChat(platform, message(false), []string{"bind", "chat-11"})
	if sent := platform.getSent(); len(sent) != 1 || !strings.Contains(sent[0], "已绑定对话") || !strings.Contains(sent[0], "existing reply") {
		t.Fatalf("typed chat binding reply = %v", sent)
	}
}

func TestChatHistoryCardRefreshKeepsPageAndLatestJumpsForward(t *testing.T) {
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "ai-trader")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create project root: %v", err)
	}
	agent, _ := newProjectChatTestData(root, 1)
	for i := 1; i <= 14; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		agent.history["chat-01"] = append(agent.history["chat-01"], HistoryEntry{
			Role: role, Content: fmt.Sprintf("history-%02d", i), Timestamp: time.Unix(int64(i), 0),
		})
	}
	storeDir := t.TempDir()
	engine := NewEngine("test", agent, nil, filepath.Join(storeDir, "sessions.json"), LangChinese)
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

	latest, err := engine.renderChatHistoryCard(sessionKey, 0, true, "")
	if err != nil {
		t.Fatalf("render latest history: %v", err)
	}
	latestText := latest.RenderText()
	if !strings.Contains(latestText, "3/3") || !strings.Contains(latestText, "history-14") || strings.Contains(latestText, "history-06") {
		t.Fatalf("latest history page = %q", latestText)
	}
	if latest.Header == nil || strings.Contains(latest.Header.Title, "3/3") {
		t.Fatalf("history header should not contain pagination: %+v", latest.Header)
	}
	messages := cardMessages(latest)
	if len(messages) != 2 || messages[0].Role != "user" || messages[1].Role != "assistant" {
		t.Fatalf("history message roles = %+v", messages)
	}
	actions := cardActionRows(latest)
	if len(actions) < 2 || len(actions[0].Buttons) != 3 || actions[0].Buttons[1].Text != "3/3" || !actions[0].Buttons[1].Disabled {
		t.Fatalf("history pagination row = %+v", actions)
	}
	values := cardButtonValues(latest)
	if !stringSliceContains(values, "nav:/chat history 2") ||
		!stringSliceContains(values, "nav:/chat refresh 3") ||
		!stringSliceContains(values, "nav:/chat latest") {
		t.Fatalf("history card actions = %v", values)
	}
	if button, ok := cardButtonByText(latest, "← 返回对话列表"); !ok || button.Value != "nav:/chat list 1" {
		t.Fatalf("history back-to-chat-list button = %+v, found=%v", button, ok)
	}

	agent.mu.Lock()
	for i := 15; i <= 19; i++ {
		agent.history["chat-01"] = append(agent.history["chat-01"], HistoryEntry{
			Role: "assistant", Content: fmt.Sprintf("history-%02d", i), Timestamp: time.Unix(int64(i), 0),
		})
	}
	agent.mu.Unlock()

	refreshed := engine.handleCardNav("nav:/chat refresh 3", sessionKey)
	if text := refreshed.RenderText(); !strings.Contains(text, "3/4") || strings.Contains(text, "history-19") {
		t.Fatalf("refresh did not preserve numeric page: %q", text)
	}
	newLatest := engine.handleCardNav("nav:/chat latest", sessionKey)
	if text := newLatest.RenderText(); !strings.Contains(text, "4/4") || !strings.Contains(text, "history-19") {
		t.Fatalf("latest action did not jump forward: %q", text)
	}
}

func TestChatHistoryCardMessageAutoRefreshesOnceAndDeduplicatesPersistedReply(t *testing.T) {
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "ai-trader")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("create project root: %v", err)
	}
	agent, _ := newProjectChatTestData(root, 1)
	storeDir := t.TempDir()
	engine := NewEngine("test", agent, nil, filepath.Join(storeDir, "sessions.json"), LangChinese)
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

	platform := &chatCardRefreshPlatform{
		stubPlatformEngine: &stubPlatformEngine{n: "test"},
		cards:              make(chan *Card, 2),
	}
	msg := &Message{SessionKey: sessionKey, Content: "CARD_USER_MESSAGE", FromChatCard: true}
	engine.prepareChatCardTurn(platform, msg)

	immediate, err := engine.renderChatHistoryCard(sessionKey, 0, true, "")
	if err != nil {
		t.Fatalf("render immediate card: %v", err)
	}
	if !cardHasMessageContent(immediate, "user", "CARD_USER_MESSAGE") {
		t.Fatalf("immediate card does not contain submitted message: %q", immediate.RenderText())
	}
	inputs := cardTextInputs(immediate)
	if len(inputs) != 1 || !inputs[0].Disabled || inputs[0].SubmitValue != "submit:/chat message" {
		t.Fatalf("immediate card input = %+v", inputs)
	}

	if msg.OnFirstResponse == nil {
		t.Fatal("expected first-response callback")
	}
	msg.OnFirstResponse("CARD_FIRST_RESPONSE")
	select {
	case updated := <-platform.cards:
		if !cardHasMessageContent(updated, "assistant", "CARD_FIRST_RESPONSE") {
			t.Fatalf("first-response card does not contain Codex response: %q", updated.RenderText())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected first-response source-card refresh")
	}

	agent.mu.Lock()
	agent.history["chat-01"] = append(agent.history["chat-01"],
		HistoryEntry{Role: "user", Content: "CARD_USER_MESSAGE", Timestamp: time.Now()},
		HistoryEntry{Role: "assistant", Content: "CARD_FIRST_RESPONSE [persisted]", Timestamp: time.Now()},
	)
	agent.mu.Unlock()
	persisted, err := engine.renderChatHistoryCard(sessionKey, 0, true, "")
	if err != nil {
		t.Fatalf("render persisted first-response card: %v", err)
	}
	assistantCount := 0
	for _, message := range cardMessages(persisted) {
		if message.Role == "assistant" {
			assistantCount++
		}
	}
	if assistantCount != 1 || !cardHasMessageContent(persisted, "assistant", "CARD_FIRST_RESPONSE [persisted]") {
		t.Fatalf("persisted first-response card duplicated assistant response: %q", persisted.RenderText())
	}

	msg.OnFirstResponse("CARD_SECOND_RESPONSE")
	select {
	case updated := <-platform.cards:
		t.Fatalf("second response unexpectedly refreshed card: %q", updated.RenderText())
	case <-time.After(100 * time.Millisecond):
	}

	manual := engine.handleCardNav("nav:/chat latest", sessionKey)
	if manual == nil {
		t.Fatal("manual latest returned nil card")
	}
	inputs = cardTextInputs(manual)
	if len(inputs) != 1 || inputs[0].Disabled {
		t.Fatalf("manual refresh should clear transient waiting state: %+v", inputs)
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

func cardMessages(card *Card) []CardMessage {
	var messages []CardMessage
	for _, element := range card.Elements {
		if message, ok := element.(CardMessage); ok {
			messages = append(messages, message)
		}
	}
	return messages
}

func cardTextInputs(card *Card) []CardTextInput {
	var inputs []CardTextInput
	for _, element := range card.Elements {
		if input, ok := element.(CardTextInput); ok {
			inputs = append(inputs, input)
		}
	}
	return inputs
}

func cardHasMessageContent(card *Card, role, content string) bool {
	for _, message := range cardMessages(card) {
		if message.Role == role && message.Content == content {
			return true
		}
	}
	return false
}

func cardActionRows(card *Card) []CardActions {
	var rows []CardActions
	for _, element := range card.Elements {
		if actions, ok := element.(CardActions); ok {
			rows = append(rows, actions)
		}
	}
	return rows
}

func cardButtonByText(card *Card, text string) (CardButton, bool) {
	for _, actions := range cardActionRows(card) {
		for _, button := range actions.Buttons {
			if button.Text == text {
				return button, true
			}
		}
	}
	return CardButton{}, false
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
		chats:        map[string][]AgentChatInfo{root: chats},
		history:      make(map[string][]HistoryEntry),
		historyCache: make(map[string][]HistoryEntry),
	}
	return agent, chats
}
