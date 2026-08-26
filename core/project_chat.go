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

const desktopControlPageSize = 20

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
		subCmd = matchSubCommand(args[0], []string{"list", "bind", "bing", "select", "switch", "new", "current"})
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
		e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgChatBound, chat.Title, shortAgentID(chat.ID)))
	case "new":
		e.cleanupInteractiveState(e.interactiveKeyForSessionKey(msg.SessionKey))
		name := strings.TrimSpace(strings.Join(args[1:], " "))
		sessions.NewSession(msg.SessionKey, name)
		if name == "" {
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatNew))
		} else {
			e.reply(p, msg.ReplyCtx, e.i18n.Tf(MsgChatNewNamed, name))
		}
	case "current":
		active := sessions.GetOrCreateActive(msg.SessionKey)
		activeID := active.GetAgentSessionID()
		if activeID == "" {
			e.reply(p, msg.ReplyCtx, e.i18n.T(MsgChatCurrentPending))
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
		return e.simpleCard(e.i18n.T(MsgProjectCardTitle), "turquoise", e.i18n.T(MsgProjectNotSupported)), nil
	}
	projects, err := provider.ListProjects(e.ctx)
	if err != nil {
		return nil, err
	}
	if len(projects) == 0 {
		return e.simpleCard(e.i18n.T(MsgProjectCardTitle), "turquoise", e.i18n.T(MsgProjectEmpty)), nil
	}
	page, start, end, totalPages := pageWindow(len(projects), page)
	selectedRoot := e.selectedProjectRoot(sessionKey)
	cb := NewCard().Title(e.i18n.Tf(MsgProjectCardTitlePaged, len(projects), page, totalPages), "turquoise")
	for i := start; i < end; i++ {
		project := projects[i]
		marker, buttonType := "◻", "default"
		if normalizeWorkspacePath(project.RootPath) == selectedRoot {
			marker, buttonType = "▶", "primary"
		}
		cb.ListItemBtn(
			e.i18n.Tf(MsgProjectCardItem, marker, project.Name, project.ChatCount, formatControlTime(project.ModifiedAt), project.RootPath),
			fmt.Sprintf("#%d", i+1), buttonType, fmt.Sprintf("cmd:/project select %d", i+1),
		)
	}
	cb.Buttons(controlNavButtons(e, "/project list", page, totalPages)...)
	if totalPages > 1 {
		cb.Note(e.i18n.Tf(MsgProjectPageHint, page, totalPages))
	}
	return cb.Build(), nil
}

func (e *Engine) renderChatListCard(sessionKey string, page int) (*Card, error) {
	provider, ok := e.agent.(ProjectChatProvider)
	if !ok {
		return e.simpleCard(e.i18n.T(MsgChatCardTitle), "turquoise", e.i18n.T(MsgProjectNotSupported)), nil
	}
	project, ok := e.currentAgentProject(extractWorkspaceChannelKey(sessionKey), provider)
	if !ok {
		return e.simpleCard(e.i18n.T(MsgChatCardTitle), "turquoise", e.i18n.T(MsgChatNoProject)), nil
	}
	agent, sessions := e.sessionContextForKey(sessionKey)
	workspaceProvider, ok := agent.(ProjectChatProvider)
	if !ok {
		return e.simpleCard(e.i18n.T(MsgChatCardTitle), "turquoise", e.i18n.T(MsgProjectNotSupported)), nil
	}
	chats, err := workspaceProvider.ListProjectChats(e.ctx, project.RootPath)
	if err != nil {
		return nil, err
	}
	if len(chats) == 0 {
		return e.simpleCard(e.i18n.Tf(MsgChatCardTitleProject, project.Name, 0, 1, 1), "turquoise", e.i18n.Tf(MsgChatEmpty, project.Name)), nil
	}
	page, start, end, totalPages := pageWindow(len(chats), page)
	activeID := sessions.GetOrCreateActive(sessionKey).GetAgentSessionID()
	cb := NewCard().Title(e.i18n.Tf(MsgChatCardTitleProject, project.Name, len(chats), page, totalPages), "turquoise")
	for i := start; i < end; i++ {
		chat := chats[i]
		marker, buttonType := "◻", "default"
		if chat.ID == activeID {
			marker, buttonType = "▶", "primary"
		}
		cb.ListItemBtn(
			e.i18n.Tf(MsgChatCardItem, marker, truncateControlTitle(chat.Title), shortAgentID(chat.ID), formatControlTime(chat.ModifiedAt)),
			fmt.Sprintf("#%d", i+1), buttonType, "cmd:/chat bind "+chat.ID,
		)
	}
	cb.Buttons(PrimaryBtn(e.i18n.T(MsgChatNewButton), "cmd:/chat new"))
	cb.Buttons(controlNavButtons(e, "/chat list", page, totalPages)...)
	if totalPages > 1 {
		cb.Note(e.i18n.Tf(MsgChatPageHint, page, totalPages))
	}
	return cb.Build(), nil
}

func controlNavButtons(e *Engine, command string, page, totalPages int) []CardButton {
	var buttons []CardButton
	if page > 1 {
		buttons = append(buttons, e.cardPrevButton(fmt.Sprintf("nav:%s %d", command, page-1)))
	}
	buttons = append(buttons, e.cardBackButton())
	if page < totalPages {
		buttons = append(buttons, e.cardNextButton(fmt.Sprintf("nav:%s %d", command, page+1)))
	}
	return buttons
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
