package core

import (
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
)

type chatCardTurnState struct {
	token         uint64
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
		userContent: strings.TrimSpace(msg.Content),
		submittedAt: time.Now(),
		waiting:     true,
	}
	e.chatCardTurnsMu.Lock()
	if e.chatCardTurns == nil {
		e.chatCardTurns = make(map[string]chatCardTurnState)
	}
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
	state, ok := e.chatCardTurns[sessionKey]
	return state, ok
}

func (e *Engine) clearChatCardTurn(sessionKey string) {
	e.chatCardTurnsMu.Lock()
	defer e.chatCardTurnsMu.Unlock()
	delete(e.chatCardTurns, sessionKey)
}

// restoreBoundChatObservers reattaches first-party chat watchers after a
// daemon restart or messaging-platform reconnect. Only active sessions whose
// persisted workspace binding still matches are restored, so stale sessions
// cannot leak replies into a different project or platform.
func (e *Engine) restoreBoundChatObservers(p Platform) {
	if p == nil || !e.multiWorkspace || e.workspaceBindings == nil || e.ctx.Err() != nil {
		return
	}
	rootObserver, ok := e.agent.(BoundChatObserver)
	if !ok || !rootObserver.ShouldObserveBoundChat() {
		return
	}
	reconstructor, ok := p.(ReplyContextReconstructor)
	if !ok {
		slog.Warn("bound chat observer restore skipped: platform cannot reconstruct replies",
			"project", e.name, "platform", p.Name())
		return
	}

	workspaces := make(map[string]struct{})
	for _, projectKey := range []string{"project:" + e.name, sharedWorkspaceBindingsKey} {
		for _, binding := range e.workspaceBindings.ListByProject(projectKey) {
			if binding == nil {
				continue
			}
			workspace := normalizeWorkspacePath(binding.Workspace)
			if workspace != "" {
				workspaces[workspace] = struct{}{}
			}
		}
	}

	restored := 0
	for workspace := range workspaces {
		agent, sessions, err := e.getOrCreateWorkspaceAgent(workspace)
		if err != nil {
			slog.Warn("bound chat observer restore failed to open workspace",
				"project", e.name, "platform", p.Name(), "workspace", workspace, "error", err)
			continue
		}
		observer, ok := agent.(BoundChatObserver)
		if !ok || !observer.ShouldObserveBoundChat() {
			continue
		}

		idToSessionKey, activeIDs := sessions.SessionKeyMap()
		for internalID := range activeIDs {
			session := sessions.FindByID(internalID)
			sessionKey := idToSessionKey[internalID]
			if session == nil || sessionKey == "" || extractPlatformName(sessionKey) != p.Name() {
				continue
			}
			binding, _, usable := e.lookupEffectiveWorkspaceBinding(extractWorkspaceChannelKey(sessionKey))
			if binding == nil || !usable || normalizeWorkspacePath(binding.Workspace) != workspace {
				continue
			}
			agentSessionID := session.GetAgentSessionID()
			if agentSessionID == "" {
				continue
			}
			if validator, ok := agent.(SessionIDValidator); ok && !validator.ValidateSessionID(e.ctx, agentSessionID) {
				slog.Info("bound chat observer restore skipped invalid chat",
					"project", e.name, "platform", p.Name(), "chat_id", agentSessionID)
				continue
			}
			replyCtx, err := reconstructor.ReconstructReplyCtx(sessionKey)
			if err != nil {
				slog.Warn("bound chat observer restore failed to reconstruct reply context",
					"project", e.name, "platform", p.Name(), "session", sessionKey, "error", err)
				continue
			}

			interactiveKey := workspace + ":" + sessionKey
			var agentOverride Agent
			if agent != e.agent {
				agentOverride = agent
			}
			state := e.getOrCreateInteractiveStateWith(interactiveKey, p, replyCtx, session, sessions, agentOverride, sessionKey)
			if state.agentSession == nil {
				continue
			}
			state.mu.Lock()
			state.platform = p
			state.replyCtx = replyCtx
			state.workspaceDir = workspace
			state.mu.Unlock()
			e.startUnsolicitedReader(state, session, sessions, interactiveKey, workspace)
			restored++
		}
	}
	if restored > 0 {
		slog.Info("bound chat observers restored", "project", e.name, "platform", p.Name(), "count", restored)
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

	agent, sessions, interactiveKey, err := e.commandContext(p, msg)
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
		chats, err := provider.ListProjectChats(e.ctx, project.RootPath)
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
		chats, err := provider.ListProjectChats(e.ctx, project.RootPath)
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
		session := sessions.SwitchToAgentSession(msg.SessionKey, chat.ID, agent.Name(), chat.Title)
		if observer, ok := agent.(BoundChatObserver); ok && observer.ShouldObserveBoundChat() {
			var agentOverride Agent
			if agent != e.agent {
				agentOverride = agent
			}
			state := e.getOrCreateInteractiveStateWith(interactiveKey, p, msg.ReplyCtx, session, sessions, agentOverride, msg.SessionKey)
			if state.agentSession == nil {
				e.reply(p, msg.ReplyCtx, e.i18n.T(MsgFailedToStartAgentSession))
				return
			}
			state.mu.Lock()
			state.platform = p
			state.replyCtx = msg.ReplyCtx
			state.workspaceDir = project.RootPath
			state.mu.Unlock()
			e.startUnsolicitedReader(state, session, sessions, interactiveKey, project.RootPath)
		}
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
		sessions.NewSession(msg.SessionKey, name)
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
		chats, err := provider.ListProjectChats(e.ctx, project.RootPath)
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
	e.workspaceBindings.Bind("project:"+e.name, channelKey, channelName, root)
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

func (e *Engine) renderProjectListText(sessionKey string, projects []AgentProjectInfo, page int) string {
	if len(projects) == 0 {
		return e.i18n.T(MsgProjectEmpty)
	}
	page, start, end, totalPages := pageWindow(len(projects), page)
	selectedRoot := e.selectedProjectRoot(sessionKey)
	var sb strings.Builder
	sb.WriteString(e.i18n.Tf(MsgProjectListTitle, len(projects), page, totalPages))
	for i := start; i < end; i++ {
		project := projects[i]
		marker := "◻"
		if normalizeWorkspacePath(project.RootPath) == selectedRoot {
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
	selectedRoot := e.selectedProjectRoot(sessionKey)
	cb := NewCard().Title(e.i18n.Tf(MsgProjectCardTitleCount, len(projects)), "turquoise")
	for i := start; i < end; i++ {
		project := projects[i]
		marker, buttonType := "◻", "default"
		if normalizeWorkspacePath(project.RootPath) == selectedRoot {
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
	chats, err := workspaceProvider.ListProjectChats(e.ctx, project.RootPath)
	if err != nil {
		return nil, err
	}
	active := sessions.GetOrCreateActive(sessionKey)
	activeID := active.GetAgentSessionID()
	hasPendingChat := isPendingProjectChat(active)
	totalChats := len(chats)
	if hasPendingChat {
		totalChats++
	}
	newChatButton := DefaultBtn(e.i18n.T(MsgChatNewButton), "cmd:/chat new")
	newChatButton.Extra = map[string]string{"refresh_action": "nav:/chat list 1"}
	if totalChats == 0 {
		emptyNewChatButton := newChatButton
		emptyNewChatButton.Type = "primary"
		return NewCard().Title(e.i18n.Tf(MsgChatCardTitleProject, project.Name, 0), "turquoise").
			Markdown(e.i18n.Tf(MsgChatEmpty, project.Name)).
			ButtonsEqual(emptyNewChatButton, e.chatListBackButton(sessionKey)).Build(), nil
	}
	page, start, end, totalPages := pageWindow(totalChats, page)
	hasBoundChat := hasPendingChat
	for _, chat := range chats {
		if chat.ID == activeID {
			hasBoundChat = true
			break
		}
	}
	cb := NewCard().Title(e.i18n.Tf(MsgChatCardTitleProject, project.Name, totalChats), "turquoise")
	for position := start; position < end; position++ {
		if hasPendingChat && position == 0 {
			cb.ListItemBtnExtra(
				e.i18n.Tf(MsgChatCardItem, "▶", e.pendingChatTitle(active), e.i18n.T(MsgChatPendingStatus), formatControlTime(active.GetUpdatedAt())),
				e.i18n.T(MsgChatPendingBadge), "primary", "nav:/chat list 1", nil,
			)
			continue
		}
		chatIndex := position
		if hasPendingChat {
			chatIndex--
		}
		chat := chats[chatIndex]
		marker, buttonType := "◻", "default"
		if chat.ID == activeID {
			marker, buttonType = "▶", "primary"
		}
		cb.ListItemBtnExtra(
			e.i18n.Tf(MsgChatCardItem, marker, truncateControlTitle(chat.Title), shortAgentID(chat.ID), formatControlTime(chat.ModifiedAt)),
			fmt.Sprintf("#%d", chatIndex+1), buttonType, "cmd:/chat bind "+chat.ID,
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

func isPendingProjectChat(session *Session) bool {
	if session == nil || session.GetAgentSessionID() != "" {
		return false
	}
	return strings.TrimSpace(session.GetName()) != "default"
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
	selectedRoot := e.selectedProjectRoot(sessionKey)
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
		if normalizeWorkspacePath(project.RootPath) == selectedRoot {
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
		if turn.userContent != "" && !chatHistoryContains(entries, "user", turn.userContent) {
			entries = append(entries, HistoryEntry{Role: "user", Content: turn.userContent, Timestamp: turn.submittedAt})
		}
		if turn.firstResponse != "" &&
			!chatHistoryContains(entries, "assistant", turn.firstResponse) &&
			!chatHistoryHasAssistantAfterUser(entries, turn.userContent) {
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
		e.chatHistoryPages = make(map[string]int)
	}
	e.chatHistoryPages[sessionKey] = page
}

func (e *Engine) lastChatHistoryPage(sessionKey string) int {
	e.chatHistoryPagesMu.Lock()
	defer e.chatHistoryPagesMu.Unlock()
	return e.chatHistoryPages[sessionKey]
}

func (e *Engine) clearChatHistoryPage(sessionKey string) {
	e.chatHistoryPagesMu.Lock()
	delete(e.chatHistoryPages, sessionKey)
	e.chatHistoryPagesMu.Unlock()
	e.clearChatCardTurn(sessionKey)
}

func chatHistoryContains(entries []HistoryEntry, role, content string) bool {
	want := strings.TrimSpace(content)
	if want == "" {
		return true
	}
	for _, entry := range entries {
		if entry.Role == role && strings.TrimSpace(entry.Content) == want {
			return true
		}
	}
	return false
}

// chatHistoryHasAssistantAfterUser reports whether the persisted history has
// already recorded a response for the optimistic chat-card turn. The content
// delivered to a platform may differ from the rollout text after references
// are rendered, so exact assistant-text comparison alone cannot deduplicate it.
func chatHistoryHasAssistantAfterUser(entries []HistoryEntry, userContent string) bool {
	want := strings.TrimSpace(userContent)
	if want == "" {
		return false
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Role != "user" || strings.TrimSpace(entries[i].Content) != want {
			continue
		}
		for _, entry := range entries[i+1:] {
			if entry.Role == "user" {
				return false
			}
			if entry.Role == "assistant" && strings.TrimSpace(entry.Content) != "" {
				return true
			}
		}
		return false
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

func (e *Engine) selectedProjectRoot(sessionKey string) string {
	channelKey := extractWorkspaceChannelKey(sessionKey)
	if channelKey == "" {
		return ""
	}
	binding, _, usable := e.lookupEffectiveWorkspaceBinding(channelKey)
	if binding == nil || !usable {
		return ""
	}
	return normalizeWorkspacePath(binding.Workspace)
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
