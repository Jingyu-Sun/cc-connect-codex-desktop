package core

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	desktopControlPageSize     = 10
	desktopChatHistoryPageSize = 6
	chatCardMessageMaxLength   = 4000
	chatCardTurnStateMax       = 256
	chatCardTurnStateTTL       = 2 * time.Hour
	chatHistoryPageStateMax    = 256
	chatHistoryPageStateTTL    = 24 * time.Hour
)

type chatHistoryPageState struct {
	page       int
	lastAccess time.Time
}

type chatCardTurnState struct {
	token         uint64
	requestID     string
	userContent   string
	firstResponse string
	submittedAt   time.Time
	respondedAt   time.Time
	waiting       bool
}

// prepareChatCardTurn records the message shown optimistically in the source
// card and installs the one-shot callback used by a turn-scoped platform
// wrapper when the agent produces its first visible response.
func (e *Engine) prepareChatCardTurn(p Platform, msg *Message) {
	if msg == nil || !msg.FromChatCard {
		return
	}
	token := e.chatCardTurnSeq.Add(1)
	state := chatCardTurnState{
		token:       token,
		requestID:   strings.TrimSpace(msg.MessageID),
		userContent: strings.TrimSpace(msg.Content),
		submittedAt: time.Now(),
		waiting:     true,
	}
	e.chatCardTurnsMu.Lock()
	if e.chatCardTurns == nil {
		e.chatCardTurns = make(map[string]chatCardTurnState)
	}
	pruneChatCardTurns(e.chatCardTurns, msg.SessionKey, state.submittedAt)
	e.chatCardTurns[msg.SessionKey] = state
	e.chatCardTurnsMu.Unlock()

	msg.OnFirstResponse = func(content string) {
		content = strings.TrimSpace(content)
		if content == "" || !e.recordChatCardFirstResponse(msg.SessionKey, token, content) {
			return
		}
		refresher, ok := p.(CardRefresher)
		if !ok {
			return
		}
		go func() {
			card, err := e.renderChatHistoryCard(msg.SessionKey, 0, true, "")
			if err != nil {
				slog.Warn("chat card first-response render failed", "session", msg.SessionKey, "error", err)
				return
			}
			if err := refresher.RefreshCard(e.ctx, msg.SessionKey, card); err != nil {
				slog.Warn("chat card first-response refresh failed", "session", msg.SessionKey, "error", err)
			}
		}()
	}
}

func (e *Engine) recordChatCardFirstResponse(sessionKey string, token uint64, content string) bool {
	e.chatCardTurnsMu.Lock()
	defer e.chatCardTurnsMu.Unlock()
	state, ok := e.chatCardTurns[sessionKey]
	if !ok || state.token != token || state.firstResponse != "" {
		return false
	}
	state.firstResponse = content
	state.respondedAt = time.Now()
	state.waiting = false
	e.chatCardTurns[sessionKey] = state
	return true
}

func (e *Engine) chatCardTurn(sessionKey string) (chatCardTurnState, bool) {
	e.chatCardTurnsMu.Lock()
	defer e.chatCardTurnsMu.Unlock()
	pruneChatCardTurns(e.chatCardTurns, sessionKey, time.Now())
	state, ok := e.chatCardTurns[sessionKey]
	return state, ok
}

func (e *Engine) clearChatCardTurn(sessionKey string) {
	e.chatCardTurnsMu.Lock()
	defer e.chatCardTurnsMu.Unlock()
	delete(e.chatCardTurns, sessionKey)
}

func pruneChatCardTurns(states map[string]chatCardTurnState, keepKey string, now time.Time) {
	for key, state := range states {
		if key == keepKey {
			continue
		}
		lastAccess := state.respondedAt
		if lastAccess.Before(state.submittedAt) {
			lastAccess = state.submittedAt
		}
		if !lastAccess.IsZero() && now.Sub(lastAccess) > chatCardTurnStateTTL {
			delete(states, key)
		}
	}
	limit := chatCardTurnStateMax
	if _, exists := states[keepKey]; !exists {
		limit--
	}
	for len(states) > limit {
		oldestKey := ""
		var oldest time.Time
		for key, state := range states {
			if key == keepKey {
				continue
			}
			lastAccess := state.respondedAt
			if lastAccess.Before(state.submittedAt) {
				lastAccess = state.submittedAt
			}
			if oldestKey == "" || lastAccess.Before(oldest) {
				oldestKey, oldest = key, lastAccess
			}
		}
		if oldestKey == "" {
			return
		}
		delete(states, oldestKey)
	}
}

func (e *Engine) cmdProject(p Platform, msg *Message, args []string) {
	provider, ok := e.agent.(ProjectChatProvider)
	if !ok {
		e.reply(p, msg.ReplyCtx, e.i18n.T(MsgProjectNotSupported))
		return
	}
	if !e.multiWorkspace || e.workspaceBindings == nil {
		e.reply(p, msg.ReplyCtx, e.i18n.T(MsgProjectNeedsMultiWorkspace))
		return
	}

	subCmd := ""
	if len(args) > 0 {
		subCmd = matchSubCommand(args[0], []string{"list", "select", "current"})
	}
	switch subCmd {
	case "list":
		page := commandPage(args[1:])
		if supportsCards(p) {
			card, err := e.renderProjectListCard(msg.SessionKey, page)
			if err != nil {
				e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
				return
			}
			e.replyWithCard(p, msg.ReplyCtx, card)
			return
		}
		projects, err := provider.ListProjects(e.ctx)
		if err != nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
			return
		}
		e.reply(p, msg.ReplyCtx, e.renderProjectListText(msg.SessionKey, projects, page))
	case "select":
		if len(args) < 2 {
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgProjectSelectUsage))
			return
		}
		projects, err := provider.ListProjects(e.ctx)
		if err != nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
			return
		}
		query := strings.TrimSpace(strings.Join(args[1:], " "))
		project := matchAgentProject(projects, query)
		if project == nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgProjectNotFound, query))
			return
		}
		if err := e.selectProject(p, msg, *project); err != nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
			return
		}
		if msg.FromCardAction && msg.RefreshesSourceCard {
			return
		}
		e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgProjectSelected, project.Name, project.RootPath))
	case "current":
		project, ok := e.currentAgentProject(effectiveWorkspaceChannelKey(msg), provider)
		if !ok {
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgProjectNoSelection))
			return
		}
		e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgProjectCurrent, project.Name, project.RootPath))
	default:
		e.reply(p, msg.ReplyCtx, e.i18n.T(MsgProjectUsage))
	}
}

func (e *Engine) cmdChat(p Platform, msg *Message, args []string) {
	if !e.multiWorkspace || e.workspaceBindings == nil {
		e.reply(p, msg.ReplyCtx, e.i18n.T(MsgProjectNeedsMultiWorkspace))
		return
	}
	projectProvider, ok := e.agent.(ProjectChatProvider)
	if !ok {
		e.reply(p, msg.ReplyCtx, e.i18n.T(MsgProjectNotSupported))
		return
	}
	project, ok := e.currentAgentProject(effectiveWorkspaceChannelKey(msg), projectProvider)
	if !ok {
		e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatNoProject))
		return
	}

	agent, sessions, _, err := e.commandContext(p, msg)
	if err != nil {
		e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
		return
	}
	provider, ok := agent.(ProjectChatProvider)
	if !ok {
		e.reply(p, msg.ReplyCtx, e.i18n.T(MsgProjectNotSupported))
		return
	}

	subCmd := ""
	if len(args) > 0 {
		subCmd = matchSubCommand(args[0], []string{"list", "bind", "bing", "select", "switch", "new", "current", "history", "refresh", "latest"})
		switch subCmd {
		case "bing", "select", "switch":
			subCmd = "bind"
		}
	}
	switch subCmd {
	case "list":
		page := commandPage(args[1:])
		if supportsCards(p) {
			card, err := e.renderChatListCard(msg.SessionKey, page)
			if err != nil {
				e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
				return
			}
			e.replyWithCard(p, msg.ReplyCtx, card)
			return
		}
		chats, err := listAgentProjectChats(e.ctx, provider, project)
		if err != nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
			return
		}
		e.reply(p, msg.ReplyCtx, e.renderChatListText(msg.SessionKey, project, chats, page))
	case "bind":
		if len(args) < 2 {
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatBindUsage))
			return
		}
		chats, err := listAgentProjectChats(e.ctx, provider, project)
		if err != nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
			return
		}
		query := strings.TrimSpace(strings.Join(args[1:], " "))
		chat := matchAgentChat(chats, query)
		if chat == nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgChatNotFound, query))
			return
		}
		e.cleanupInteractiveState(e.interactiveKeyForSessionKey(msg.SessionKey))
		e.clearChatHistoryPage(msg.SessionKey)
		sessions.SwitchToAgentSession(msg.SessionKey, chat.ID, agent.Name(), chat.Title)
		if msg.FromCardAction && msg.RefreshesSourceCard {
			return
		}
		boundNotice := e.i18n.Tf(MsgChatBound, chat.Title, shortAgentID(chat.ID))
		if _, ok := agent.(ProjectChatHistoryProvider); ok {
			card, historyErr := e.renderChatHistoryCard(msg.SessionKey, 0, true, boundNotice)
			if historyErr == nil {
				e.replyWithCard(p, msg.ReplyCtx, card)
				return
			}
			slog.Warn("bound chat history unavailable", "chat_id", chat.ID, "error", historyErr)
		}
		e.reply(p, msg.ReplyCtx, boundNotice)
	case "new":
		e.cleanupInteractiveState(e.interactiveKeyForSessionKey(msg.SessionKey))
		e.clearChatHistoryPage(msg.SessionKey)
		name := strings.TrimSpace(strings.Join(args[1:], " "))
		pending := sessions.NewSession(msg.SessionKey, name)
		pending.MarkPendingProjectChat()
		sessions.Save()
		if msg.FromCardAction && msg.RefreshesSourceCard {
			return
		}
		if name == "" {
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatNew))
		} else {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgChatNewNamed, name))
		}
	case "current":
		active := sessions.GetOrCreateActive(msg.SessionKey)
		activeID := active.GetAgentSessionID()
		if activeID == "" {
			if supportsCards(p) {
				card, historyErr := e.renderChatHistoryCard(msg.SessionKey, 0, false, "")
				if historyErr == nil {
					e.replyWithCard(p, msg.ReplyCtx, card)
					return
				}
				slog.Warn("pending chat card unavailable", "error", historyErr)
			}
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatCurrentPending))
			return
		}
		if _, historyOK := agent.(ProjectChatHistoryProvider); historyOK {
			card, historyErr := e.renderChatHistoryCard(msg.SessionKey, e.lastChatHistoryPage(msg.SessionKey), false, "")
			if historyErr != nil {
				e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, historyErr))
				return
			}
			e.replyWithCard(p, msg.ReplyCtx, card)
			return
		}
		chats, err := listAgentProjectChats(e.ctx, provider, project)
		if err != nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, err))
			return
		}
		for _, chat := range chats {
			if chat.ID == activeID {
				e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgChatCurrent, chat.Title, shortAgentID(chat.ID)))
				return
			}
		}
		e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgChatCurrent, active.GetName(), shortAgentID(activeID)))
	case "history", "refresh", "latest":
		if _, ok := agent.(ProjectChatHistoryProvider); !ok {
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatHistoryNotSupported))
			return
		}
		page := 0
		refresh := subCmd == "refresh" || subCmd == "latest"
		if refresh {
			e.clearChatCardTurn(msg.SessionKey)
		}
		if subCmd == "refresh" {
			page = e.lastChatHistoryPage(msg.SessionKey)
		}
		if subCmd == "latest" && len(args) > 1 {
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatHistoryUsage))
			return
		}
		if len(args) > 1 {
			if strings.EqualFold(args[1], "latest") {
				page = 0
			} else if n, parseErr := strconv.Atoi(args[1]); parseErr == nil && n > 0 {
				page = n
			} else {
				e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatHistoryUsage))
				return
			}
		}
		card, historyErr := e.renderChatHistoryCard(msg.SessionKey, page, refresh, "")
		if historyErr != nil {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgWsResolutionError, historyErr))
			return
		}
		e.replyWithCard(p, msg.ReplyCtx, card)
	default:
		e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatUsage))
	}
}

func (e *Engine) selectProject(p Platform, msg *Message, project AgentProjectInfo) error {
	root := normalizeWorkspacePath(project.RootPath)
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf(e.i18n.T(MsgProjectRootMissing), root)
	}
	if !info.IsDir() {
		return fmt.Errorf(e.i18n.T(MsgProjectRootMissing), root)
	}
	channelKey := effectiveWorkspaceChannelKey(msg)
	if channelKey == "" {
		return fmt.Errorf("cannot determine project binding scope")
	}

	oldInteractiveKey := e.interactiveKeyForSessionKey(msg.SessionKey)
	e.cleanupInteractiveState(oldInteractiveKey)
	e.clearSendWorkDir(msg.SessionKey)

	channelName := strings.TrimSpace(msg.ChatName)
	if channelName == "" {
		if resolver, ok := p.(ChannelNameResolver); ok {
			channelName, _ = resolver.ResolveChannelName(effectiveChannelID(msg))
		}
	}
	e.workspaceBindings.BindAgentProject("project:"+e.name, channelKey, channelName, root, project.ID)
	return nil
}

func (e *Engine) clearSendWorkDir(sessionKey string) {
	keys := []string{sessionKey, directParticipantKeyForSession(sessionKey)}
	e.sendWorkDirMu.Lock()
	defer e.sendWorkDirMu.Unlock()
	for _, key := range keys {
		if key != "" {
			delete(e.sendWorkDirs, key)
		}
	}
}

func (e *Engine) currentAgentProject(channelKey string, provider ProjectChatProvider) (AgentProjectInfo, bool) {
	if channelKey == "" {
		return AgentProjectInfo{}, false
	}
	binding, _, usable := e.lookupEffectiveWorkspaceBinding(channelKey)
	if binding == nil || !usable {
		return AgentProjectInfo{}, false
	}
	root := normalizeWorkspacePath(binding.Workspace)
	projects, err := provider.ListProjects(e.ctx)
	if err == nil {
		if projectID := strings.TrimSpace(binding.AgentProjectID); projectID != "" {
			for _, project := range projects {
				if project.ID == projectID {
					return project, true
				}
			}
		}
		for _, project := range projects {
			if normalizeWorkspacePath(project.RootPath) == root {
				return project, true
			}
		}
	}
	return AgentProjectInfo{
		ID:       "cwd:" + root,
		Name:     filepath.Base(root),
		RootPath: root,
	}, true
}

func listAgentProjectChats(ctx context.Context, provider ProjectChatProvider, project AgentProjectInfo) ([]AgentChatInfo, error) {
	if exact, ok := provider.(ProjectChatByProjectProvider); ok {
		return exact.ListProjectChatsForProject(ctx, project)
	}
	return provider.ListProjectChats(ctx, project.RootPath)
}

func (e *Engine) renderProjectListText(sessionKey string, projects []AgentProjectInfo, page int) string {
	if len(projects) == 0 {
		return e.i18n.T(MsgProjectEmpty)
	}
	page, start, end, totalPages := pageWindow(len(projects), page)
	selectedID, selectedRoot := e.selectedProjectIdentity(sessionKey)
	var sb strings.Builder
	sb.WriteString(e.i18n.Tf(MsgProjectListTitle, len(projects), page, totalPages))
	for i := start; i < end; i++ {
		project := projects[i]
		marker := "◻"
		if (selectedID != "" && project.ID == selectedID) || (selectedID == "" && normalizeWorkspacePath(project.RootPath) == selectedRoot) {
			marker = "▶"
		}
		sb.WriteString(e.i18n.Tf(MsgProjectListItem, marker, i+1, project.Name, project.ChatCount,
			formatControlTime(project.ModifiedAt), project.RootPath))
	}
	if totalPages > 1 {
		sb.WriteString(e.i18n.Tf(MsgProjectPageHint, page, totalPages))
	}
	return sb.String()
}

func (e *Engine) renderChatListText(sessionKey string, project AgentProjectInfo, chats []AgentChatInfo, page int) string {
	if len(chats) == 0 {
		return e.i18n.Tf(MsgChatEmpty, project.Name)
	}
	page, start, end, totalPages := pageWindow(len(chats), page)
	_, sessions := e.sessionContextForKey(sessionKey)
	activeID := sessions.GetOrCreateActive(sessionKey).GetAgentSessionID()
	var sb strings.Builder
	sb.WriteString(e.i18n.Tf(MsgChatListTitle, project.Name, len(chats), page, totalPages))
	for i := start; i < end; i++ {
		chat := chats[i]
		marker := "◻"
		if chat.ID == activeID {
			marker = "▶"
		}
		sb.WriteString(e.i18n.Tf(MsgChatListItem, marker, i+1, truncateControlTitle(chat.Title),
			shortAgentID(chat.ID), formatControlTime(chat.ModifiedAt)))
	}
	if totalPages > 1 {
		sb.WriteString(e.i18n.Tf(MsgChatPageHint, page, totalPages))
	}
	return sb.String()
}

func (e *Engine) renderProjectListCard(sessionKey string, page int) (*Card, error) {
	provider, ok := e.agent.(ProjectChatProvider)
	if !ok {
		return NewCard().Title(e.i18n.T(MsgProjectCardTitle), "turquoise").
			Markdown(e.i18n.T(MsgProjectNotSupported)).Buttons(e.projectListBackButton()).Build(), nil
	}
	projects, err := provider.ListProjects(e.ctx)
	if err != nil {
		return nil, err
	}
	if len(projects) == 0 {
		return NewCard().Title(e.i18n.T(MsgProjectCardTitle), "turquoise").
			Markdown(e.i18n.T(MsgProjectEmpty)).Buttons(e.projectListBackButton()).Build(), nil
	}
	page, start, end, totalPages := pageWindow(len(projects), page)
	selectedID, selectedRoot := e.selectedProjectIdentity(sessionKey)
	cb := NewCard().Title(e.i18n.Tf(MsgProjectCardTitleCount, len(projects)), "turquoise")
	for i := start; i < end; i++ {
		project := projects[i]
		marker, buttonType := "◻", "default"
		if (selectedID != "" && project.ID == selectedID) || (selectedID == "" && normalizeWorkspacePath(project.RootPath) == selectedRoot) {
			marker, buttonType = "▶", "primary"
		}
		cb.ListItemBtnExtra(
			e.i18n.Tf(MsgProjectCardItem, marker, project.Name, project.ChatCount, formatControlTime(project.ModifiedAt), project.RootPath),
			fmt.Sprintf("#%d", i+1), buttonType, fmt.Sprintf("cmd:/project select %d", i+1),
			map[string]string{"refresh_action": fmt.Sprintf("nav:/project list %d", page)},
		)
	}
	cb.ButtonsEqual(controlPaginationButtons(e, "/project list", page, totalPages)...)
	chatsButton := DisabledBtn(e.i18n.T(MsgChatHistoryChatsButton))
	if selectedRoot != "" {
		chatsButton = PrimaryBtn(e.i18n.T(MsgChatHistoryChatsButton), "nav:/chat list 1")
	}
	cb.ButtonsEqual(chatsButton, e.projectListBackButton())
	return cb.Build(), nil
}

func (e *Engine) renderChatListCard(sessionKey string, page int) (*Card, error) {
	provider, ok := e.agent.(ProjectChatProvider)
	if !ok {
		return NewCard().Title(e.i18n.T(MsgChatCardTitle), "turquoise").
			Markdown(e.i18n.T(MsgProjectNotSupported)).Buttons(e.chatListBackButton(sessionKey)).Build(), nil
	}
	project, ok := e.currentAgentProject(extractWorkspaceChannelKey(sessionKey), provider)
	if !ok {
		return NewCard().Title(e.i18n.T(MsgChatCardTitle), "turquoise").
			Markdown(e.i18n.T(MsgChatNoProject)).Buttons(e.chatListBackButton(sessionKey)).Build(), nil
	}
	agent, sessions := e.sessionContextForKey(sessionKey)
	workspaceProvider, ok := agent.(ProjectChatProvider)
	if !ok {
		return NewCard().Title(e.i18n.T(MsgChatCardTitle), "turquoise").
			Markdown(e.i18n.T(MsgProjectNotSupported)).Buttons(e.chatListBackButton(sessionKey)).Build(), nil
	}
	chats, err := listAgentProjectChats(e.ctx, workspaceProvider, project)
	if err != nil {
		return nil, err
	}
	if sessions.DiscardActiveUnstartedSession(sessionKey) {
		e.clearChatHistoryPage(sessionKey)
	}
	activeID := sessions.GetOrCreateActive(sessionKey).GetAgentSessionID()
	newChatButton := DefaultBtn(e.i18n.T(MsgChatNewButton), "cmd:/chat new")
	newChatButton.Extra = map[string]string{"refresh_action": "nav:/chat latest"}
	if len(chats) == 0 {
		emptyNewChatButton := newChatButton
		emptyNewChatButton.Type = "primary"
		return NewCard().Title(e.i18n.Tf(MsgChatCardTitleProject, project.Name, 0), "turquoise").
			Markdown(e.i18n.Tf(MsgChatEmpty, project.Name)).
			ButtonsEqual(emptyNewChatButton, e.chatListBackButton(sessionKey)).Build(), nil
	}
	page, start, end, totalPages := pageWindow(len(chats), page)
	hasBoundChat := false
	for _, chat := range chats {
		if chat.ID == activeID {
			hasBoundChat = true
			break
		}
	}
	cb := NewCard().Title(e.i18n.Tf(MsgChatCardTitleProject, project.Name, len(chats)), "turquoise")
	for i := start; i < end; i++ {
		chat := chats[i]
		marker, buttonType := "◻", "default"
		if chat.ID == activeID {
			marker, buttonType = "▶", "primary"
		}
		cb.ListItemBtnExtra(
			e.i18n.Tf(MsgChatCardItem, marker, truncateControlTitle(chat.Title), shortAgentID(chat.ID), formatControlTime(chat.ModifiedAt)),
			fmt.Sprintf("#%d", i+1), buttonType, "cmd:/chat bind "+chat.ID,
			map[string]string{"refresh_action": fmt.Sprintf("nav:/chat list %d", page)},
		)
	}
	cb.ButtonsEqual(controlPaginationButtons(e, "/chat list", page, totalPages)...)
	viewButton := DisabledBtn(e.i18n.T(MsgChatViewButton))
	if hasBoundChat {
		viewButton = PrimaryBtn(e.i18n.T(MsgChatViewButton), "nav:/chat latest")
	}
	cb.ButtonsEqual(
		viewButton,
		newChatButton,
		e.chatListBackButton(sessionKey),
	)
	return cb.Build(), nil
}

func (e *Engine) pendingChatTitle(session *Session) string {
	if session != nil {
		name := strings.TrimSpace(session.GetName())
		if name != "" && name != "default" && name != "session" {
			return truncateControlTitle(name)
		}
	}
	return e.i18n.T(MsgChatPendingTitle)
}

func (e *Engine) projectListBackButton() CardButton {
	return DefaultBtn(e.i18n.T(MsgProjectBackHelpButton), "nav:/help")
}

func (e *Engine) chatListBackButton(sessionKey string) CardButton {
	return DefaultBtn(e.i18n.T(MsgChatBackProjectsButton), fmt.Sprintf("nav:/project list %d", e.selectedProjectListPage(sessionKey)))
}

func (e *Engine) selectedProjectListPage(sessionKey string) int {
	selectedID, selectedRoot := e.selectedProjectIdentity(sessionKey)
	if selectedRoot == "" {
		return 1
	}
	provider, ok := e.agent.(ProjectChatProvider)
	if !ok {
		return 1
	}
	projects, err := provider.ListProjects(e.ctx)
	if err != nil {
		return 1
	}
	for i, project := range projects {
		if (selectedID != "" && project.ID == selectedID) || (selectedID == "" && normalizeWorkspacePath(project.RootPath) == selectedRoot) {
			return i/desktopControlPageSize + 1
		}
	}
	return 1
}

func (e *Engine) renderChatHistoryCard(sessionKey string, requestedPage int, refresh bool, notice string) (*Card, error) {
	agent, sessions := e.sessionContextForKey(sessionKey)
	provider, ok := agent.(ProjectChatHistoryProvider)
	if !ok {
		return nil, fmt.Errorf("%s", e.i18n.T(MsgChatHistoryNotSupported))
	}
	active := sessions.GetOrCreateActive(sessionKey)
	chatID := active.GetAgentSessionID()
	pendingChat := chatID == ""
	var page AgentChatHistoryPage
	if !pendingChat {
		loadedPage, historyErr := provider.GetProjectChatHistoryPage(e.ctx, chatID, requestedPage, desktopChatHistoryPageSize, refresh)
		if historyErr != nil {
			return nil, historyErr
		}
		page = loadedPage
	}
	e.rememberChatHistoryPage(sessionKey, page.Page)

	title := strings.TrimSpace(active.GetName())
	if title == "" {
		if pendingChat {
			title = e.pendingChatTitle(active)
		} else {
			title = e.currentSessionDisplayName(agent, sessions, chatID)
		}
	}
	pageLabel := fmt.Sprintf("%d/%d", page.Page, page.TotalPages)
	if page.TotalPages == 0 {
		pageLabel = "0/0"
	}
	cb := NewCard().Title(e.i18n.Tf(MsgChatHistoryTitle, truncateControlTitle(title)), "turquoise")
	if notice != "" {
		cb.Markdown(notice).Divider()
	}
	entries := append([]HistoryEntry(nil), page.Entries...)
	turn, hasTurn := e.chatCardTurn(sessionKey)
	isLatestPage := page.TotalPages == 0 || page.Page == page.TotalPages
	if hasTurn && isLatestPage {
		userIndex := chatHistorySubmittedUserIndex(entries, turn)
		if turn.userContent != "" && userIndex < 0 {
			entries = append(entries, HistoryEntry{
				Role: "user", Content: turn.userContent, Timestamp: turn.submittedAt, SourceID: turn.requestID,
			})
			userIndex = len(entries) - 1
		}
		if turn.firstResponse != "" &&
			!chatHistoryHasAssistantForUser(entries, userIndex) {
			entries = append(entries, HistoryEntry{Role: "assistant", Content: turn.firstResponse, Timestamp: turn.respondedAt})
		}
	}
	if len(entries) == 0 {
		if pendingChat {
			cb.Markdown(e.i18n.T(MsgChatCurrentPending))
		} else {
			cb.Markdown(e.i18n.T(MsgChatHistoryEmpty))
		}
	} else {
		maxLen := e.historyEntryMaxLen()
		for i, entry := range entries {
			if i > 0 {
				cb.Divider()
			}
			role := e.i18n.T(MsgChatHistoryUser)
			if entry.Role == "assistant" {
				role = e.i18n.T(MsgChatHistoryAssistant)
			}
			timestamp := "--:--"
			if !entry.Timestamp.IsZero() {
				timestamp = entry.Timestamp.Local().Format("01-02 15:04")
			}
			cb.Message(entry.Role, role, timestamp, truncateHistoryEntry(entry.Content, maxLen))
		}
	}
	if hasTurn && isLatestPage {
		if turn.waiting {
			cb.Note(e.i18n.T(MsgChatMessageWaiting))
		} else if turn.firstResponse != "" {
			cb.Note(e.i18n.T(MsgChatMessageResponded))
		}
	}
	status := e.i18n.T(MsgChatHistoryIdle)
	if page.Running {
		status = e.i18n.T(MsgChatHistoryRunning)
	}
	refreshedAt := "-"
	if !page.UpdatedAt.IsZero() {
		refreshedAt = page.UpdatedAt.Local().Format("01-02 15:04:05")
	}
	cb.Note(e.i18n.Tf(MsgChatHistoryMeta, page.TotalEntries, status, refreshedAt))
	cb.TextInput(
		"chat_message",
		e.i18n.T(MsgChatMessageInputPlaceholder),
		e.i18n.T(MsgChatMessageSendButton),
		"chat_message_submit",
		"submit:/chat message",
		chatCardMessageMaxLength,
		page.Running || (hasTurn && turn.waiting),
	)

	prev := DisabledBtn(e.i18n.T(MsgCardPrev))
	if page.Page > 1 {
		prev = e.cardPrevButton(fmt.Sprintf("nav:/chat history %d", page.Page-1))
	}
	next := DisabledBtn(e.i18n.T(MsgCardNext))
	if page.Page > 0 && page.Page < page.TotalPages {
		next = e.cardNextButton(fmt.Sprintf("nav:/chat history %d", page.Page+1))
	}
	cb.ButtonsEqual(prev, DisabledBtn(pageLabel), next)
	cb.ButtonsEqual(
		DefaultBtn(e.i18n.T(MsgChatHistoryRefreshButton), fmt.Sprintf("nav:/chat refresh %d", page.Page)),
		PrimaryBtn(e.i18n.T(MsgChatHistoryLatestButton), "nav:/chat latest"),
		DefaultBtn(e.i18n.T(MsgChatHistoryBackChatsButton), "nav:/chat list 1"),
	)
	cb.Note(e.i18n.T(MsgChatHistoryPageHint))
	return cb.Build(), nil
}

func (e *Engine) rememberChatHistoryPage(sessionKey string, page int) {
	e.chatHistoryPagesMu.Lock()
	defer e.chatHistoryPagesMu.Unlock()
	if e.chatHistoryPages == nil {
		e.chatHistoryPages = make(map[string]chatHistoryPageState)
	}
	now := time.Now()
	pruneChatHistoryPages(e.chatHistoryPages, sessionKey, now)
	e.chatHistoryPages[sessionKey] = chatHistoryPageState{page: page, lastAccess: now}
}

func (e *Engine) lastChatHistoryPage(sessionKey string) int {
	e.chatHistoryPagesMu.Lock()
	defer e.chatHistoryPagesMu.Unlock()
	now := time.Now()
	pruneChatHistoryPages(e.chatHistoryPages, sessionKey, now)
	state, ok := e.chatHistoryPages[sessionKey]
	if ok {
		state.lastAccess = now
		e.chatHistoryPages[sessionKey] = state
	}
	return state.page
}

func (e *Engine) clearChatHistoryPage(sessionKey string) {
	e.chatHistoryPagesMu.Lock()
	delete(e.chatHistoryPages, sessionKey)
	e.chatHistoryPagesMu.Unlock()
	e.clearChatCardTurn(sessionKey)
}

func pruneChatHistoryPages(states map[string]chatHistoryPageState, keepKey string, now time.Time) {
	for key, state := range states {
		if key != keepKey && !state.lastAccess.IsZero() && now.Sub(state.lastAccess) > chatHistoryPageStateTTL {
			delete(states, key)
		}
	}
	limit := chatHistoryPageStateMax
	if _, exists := states[keepKey]; !exists {
		limit--
	}
	for len(states) > limit {
		oldestKey := ""
		var oldest time.Time
		for key, state := range states {
			if key == keepKey {
				continue
			}
			if oldestKey == "" || state.lastAccess.Before(oldest) {
				oldestKey, oldest = key, state.lastAccess
			}
		}
		if oldestKey == "" {
			return
		}
		delete(states, oldestKey)
	}
}

func chatHistorySubmittedUserIndex(entries []HistoryEntry, turn chatCardTurnState) int {
	if turn.requestID != "" {
		for i := len(entries) - 1; i >= 0; i-- {
			if entries[i].Role == "user" && entries[i].SourceID == turn.requestID {
				return i
			}
		}
	}
	want := strings.TrimSpace(turn.userContent)
	if want == "" {
		return -1
	}
	// Rollout timestamps and the Feishu callback clock may differ slightly.
	// Requiring temporal proximity prevents an older identical prompt such as
	// “继续” from hiding the newly submitted turn.
	oldest := turn.submittedAt.Add(-5 * time.Second)
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if entry.Role == "user" && strings.TrimSpace(entry.Content) == want &&
			(!entry.Timestamp.IsZero() && !entry.Timestamp.Before(oldest)) {
			return i
		}
	}
	return -1
}

func chatHistoryHasAssistantForUser(entries []HistoryEntry, userIndex int) bool {
	if userIndex < 0 || userIndex >= len(entries) {
		return false
	}
	turnID := strings.TrimSpace(entries[userIndex].TurnID)
	for _, entry := range entries[userIndex+1:] {
		if entry.Role == "user" {
			return false
		}
		if entry.Role != "assistant" || strings.TrimSpace(entry.Content) == "" {
			continue
		}
		if turnID == "" || entry.TurnID == "" || entry.TurnID == turnID {
			return true
		}
	}
	return false
}

func controlPaginationButtons(e *Engine, command string, page, totalPages int) []CardButton {
	prev := DisabledBtn(e.i18n.T(MsgCardPrev))
	if page > 1 {
		prev = e.cardPrevButton(fmt.Sprintf("nav:%s %d", command, page-1))
	}
	next := DisabledBtn(e.i18n.T(MsgCardNext))
	if page < totalPages {
		next = e.cardNextButton(fmt.Sprintf("nav:%s %d", command, page+1))
	}
	return []CardButton{prev, DisabledBtn(fmt.Sprintf("%d/%d", page, totalPages)), next}
}

func (e *Engine) selectedProjectIdentity(sessionKey string) (string, string) {
	channelKey := extractWorkspaceChannelKey(sessionKey)
	if channelKey == "" {
		return "", ""
	}
	binding, _, usable := e.lookupEffectiveWorkspaceBinding(channelKey)
	if binding == nil || !usable {
		return "", ""
	}
	return strings.TrimSpace(binding.AgentProjectID), normalizeWorkspacePath(binding.Workspace)
}

func matchAgentProject(projects []AgentProjectInfo, query string) *AgentProjectInfo {
	if index, err := strconv.Atoi(query); err == nil && index >= 1 && index <= len(projects) {
		return &projects[index-1]
	}
	queryLower := strings.ToLower(strings.TrimSpace(query))
	for i := range projects {
		if strings.EqualFold(projects[i].ID, query) || strings.EqualFold(projects[i].Name, query) || projects[i].RootPath == query {
			return &projects[i]
		}
	}
	for i := range projects {
		if strings.HasPrefix(strings.ToLower(projects[i].ID), queryLower) || strings.Contains(strings.ToLower(projects[i].Name), queryLower) {
			return &projects[i]
		}
	}
	return nil
}

func matchAgentChat(chats []AgentChatInfo, query string) *AgentChatInfo {
	if index, err := strconv.Atoi(query); err == nil && index >= 1 && index <= len(chats) {
		return &chats[index-1]
	}
	queryLower := strings.ToLower(strings.TrimSpace(query))
	for i := range chats {
		if strings.EqualFold(chats[i].ID, query) || strings.EqualFold(chats[i].Title, query) {
			return &chats[i]
		}
	}
	for i := range chats {
		if strings.HasPrefix(strings.ToLower(chats[i].ID), queryLower) || strings.Contains(strings.ToLower(chats[i].Title), queryLower) {
			return &chats[i]
		}
	}
	return nil
}

func pageWindow(total, requested int) (page, start, end, totalPages int) {
	totalPages = (total + desktopControlPageSize - 1) / desktopControlPageSize
	if totalPages < 1 {
		totalPages = 1
	}
	page = requested
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	start = (page - 1) * desktopControlPageSize
	end = start + desktopControlPageSize
	if end > total {
		end = total
	}
	return page, start, end, totalPages
}

func commandPage(args []string) int {
	if len(args) == 0 {
		return 1
	}
	page, err := strconv.Atoi(args[0])
	if err != nil || page < 1 {
		return 1
	}
	return page
}

func shortAgentID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

func truncateControlTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	runes := []rune(title)
	if len(runes) > 48 {
		return string(runes[:48]) + "…"
	}
	if title == "" {
		return "Untitled"
	}
	return title
}

func formatControlTime(value time.Time) string {
	if value.IsZero() {
		return "—"
	}
	return value.Local().Format("01-02 15:04")
}
