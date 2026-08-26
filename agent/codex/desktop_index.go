package codex

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/chenhg5/cc-connect/core"
	_ "modernc.org/sqlite"
)

const codexDesktopSource = "vscode"

type codexDesktopThread struct {
	ID          string
	RootPath    string
	RolloutPath string
}

type codexDesktopThreadStore interface {
	Lookup(ctx context.Context, threadID string) (codexDesktopThread, error)
	VisibleIDs(ctx context.Context, rootPath string) (map[string]struct{}, error)
	FindNew(ctx context.Context, rootPath string, previous map[string]struct{}) (codexDesktopThread, error)
}

type sqliteDesktopThreadStore struct {
	codexHome string
}

func newCodexDesktopThreadStore(codexHome string) codexDesktopThreadStore {
	return &sqliteDesktopThreadStore{codexHome: codexHome}
}

func (s *sqliteDesktopThreadStore) Lookup(ctx context.Context, threadID string) (codexDesktopThread, error) {
	db, err := openCodexStateDB(ctx, s.codexHome)
	if err != nil {
		return codexDesktopThread{}, err
	}
	defer db.Close()

	columns, err := sqliteTableColumns(ctx, db, "threads")
	if err != nil {
		return codexDesktopThread{}, err
	}
	if !columns["rollout_path"] {
		return codexDesktopThread{}, fmt.Errorf("codex: threads table is missing rollout_path")
	}
	var record codexDesktopThread
	var rollout sql.NullString
	err = db.QueryRowContext(ctx, fmt.Sprintf(`
		SELECT id, cwd, rollout_path
		FROM threads
		WHERE id = ? AND %s`, desktopThreadWhere(columns)), strings.TrimSpace(threadID)).
		Scan(&record.ID, &record.RootPath, &rollout)
	if err == sql.ErrNoRows {
		return codexDesktopThread{}, fmt.Errorf("codex: Desktop chat %s was not found", threadID)
	}
	if err != nil {
		return codexDesktopThread{}, fmt.Errorf("codex: read Desktop chat %s: %w", threadID, err)
	}
	record.RootPath = normalizeDesktopRoot(record.RootPath)
	record.RolloutPath = strings.TrimSpace(rollout.String)
	if record.RolloutPath == "" {
		return codexDesktopThread{}, fmt.Errorf("codex: Desktop chat %s has no conversation log yet", threadID)
	}
	return record, nil
}

func (s *sqliteDesktopThreadStore) VisibleIDs(ctx context.Context, rootPath string) (map[string]struct{}, error) {
	db, err := openCodexStateDB(ctx, s.codexHome)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	columns, err := sqliteTableColumns(ctx, db, "threads")
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id FROM threads WHERE %s AND cwd = ?`, desktopThreadWhere(columns)), normalizeDesktopRoot(rootPath))
	if err != nil {
		return nil, fmt.Errorf("codex: list Desktop chat ids: %w", err)
	}
	defer rows.Close()
	ids := make(map[string]struct{})
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("codex: scan Desktop chat id: %w", err)
		}
		ids[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("codex: iterate Desktop chat ids: %w", err)
	}
	return ids, nil
}

func (s *sqliteDesktopThreadStore) FindNew(ctx context.Context, rootPath string, previous map[string]struct{}) (codexDesktopThread, error) {
	db, err := openCodexStateDB(ctx, s.codexHome)
	if err != nil {
		return codexDesktopThread{}, err
	}
	defer db.Close()
	columns, err := sqliteTableColumns(ctx, db, "threads")
	if err != nil {
		return codexDesktopThread{}, err
	}
	if !columns["rollout_path"] {
		return codexDesktopThread{}, fmt.Errorf("codex: threads table is missing rollout_path")
	}
	updatedExpr := "updated_at"
	if columns["recency_at"] {
		updatedExpr = "COALESCE(NULLIF(recency_at, 0), updated_at)"
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, cwd, rollout_path
		FROM threads
		WHERE %s AND cwd = ? AND rollout_path IS NOT NULL AND rollout_path <> ''
		ORDER BY %s DESC`, desktopThreadWhere(columns), updatedExpr), normalizeDesktopRoot(rootPath))
	if err != nil {
		return codexDesktopThread{}, fmt.Errorf("codex: find new Desktop chat: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var record codexDesktopThread
		if err := rows.Scan(&record.ID, &record.RootPath, &record.RolloutPath); err != nil {
			return codexDesktopThread{}, fmt.Errorf("codex: scan new Desktop chat: %w", err)
		}
		if _, exists := previous[record.ID]; exists {
			continue
		}
		record.RootPath = normalizeDesktopRoot(record.RootPath)
		record.RolloutPath = strings.TrimSpace(record.RolloutPath)
		return record, nil
	}
	if err := rows.Err(); err != nil {
		return codexDesktopThread{}, fmt.Errorf("codex: iterate new Desktop chats: %w", err)
	}
	return codexDesktopThread{}, sql.ErrNoRows
}

// ListProjects returns the project groups shown by Codex Desktop. Newer
// Codex databases have explicit projects/project_roots tables. Some Desktop
// releases (including the schema that first introduced those tables) leave
// them empty, so cwd grouping of Desktop-owned user threads remains the
// compatibility fallback.
func (a *Agent) ListProjects(ctx context.Context) ([]core.AgentProjectInfo, error) {
	a.mu.RLock()
	codexHome := a.codexHome
	a.mu.RUnlock()

	db, err := openCodexStateDB(ctx, codexHome)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	// This JSON file is the Desktop application's actual sidebar state. It
	// carries user-visible names for both local Codex projects and ChatGPT
	// projects (whose directories are otherwise opaque g-p-* identifiers), as
	// well as the unified sidebar order.
	projects, err := listCodexSidebarProjects(ctx, db, codexHome)
	if err != nil {
		return nil, err
	}
	if len(projects) > 0 {
		return projects, nil
	}

	projects, err = listPersistedCodexProjects(ctx, db)
	if err != nil {
		return nil, err
	}
	if len(projects) > 0 {
		for i := range projects {
			chats, chatErr := listCodexDesktopChats(ctx, db, projects[i].RootPath)
			if chatErr != nil {
				return nil, chatErr
			}
			projects[i].ChatCount = len(chats)
			if len(chats) > 0 {
				projects[i].ModifiedAt = chats[0].ModifiedAt
			}
		}
		return projects, nil
	}

	return listCWDGroupedCodexProjects(ctx, db)
}

type codexGlobalProject struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	RootPaths []string `json:"rootPaths"`
	UpdatedAt int64    `json:"updatedAt"`
}

type codexGlobalState struct {
	LocalProjects map[string]codexGlobalProject `json:"local-projects"`
	ProjectOrder  []string                      `json:"project-order"`
	ElectronState struct {
		UnifiedProjectOrder  []string          `json:"unified-sidebar-project-order-v1"`
		ComposerPromptDrafts map[string]string `json:"composer-prompt-drafts-v1"`
	} `json:"electron-persisted-atom-state"`
}

func codexDesktopComposerKnownEmpty(codexHome, threadID string) (bool, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" || strings.TrimSpace(codexHome) == "" {
		return false, nil
	}
	state, err := readCodexGlobalState(codexHome)
	if err != nil {
		return false, err
	}
	if state == nil {
		return false, nil
	}
	for _, key := range []string{"local:" + threadID, threadID} {
		if strings.TrimSpace(state.ElectronState.ComposerPromptDrafts[key]) != "" {
			return false, fmt.Errorf("Codex Desktop composer contains an unsent draft; clear it in Codex Desktop before sending from Feishu")
		}
	}
	return true, nil
}

func listCodexSidebarProjects(ctx context.Context, db *sql.DB, codexHome string) ([]core.AgentProjectInfo, error) {
	state, err := readCodexGlobalState(codexHome)
	if err != nil {
		return nil, err
	}
	if state == nil || len(state.LocalProjects) == 0 {
		return nil, nil
	}

	order := make([]string, 0, len(state.ElectronState.UnifiedProjectOrder))
	for _, entry := range state.ElectronState.UnifiedProjectOrder {
		id := strings.TrimPrefix(entry, "codex:project:")
		id = strings.TrimPrefix(id, "chatgpt:project:")
		if id != "" {
			order = append(order, id)
		}
	}
	if len(order) == 0 {
		order = append(order, state.ProjectOrder...)
	}
	if len(order) == 0 {
		for id := range state.LocalProjects {
			order = append(order, id)
		}
		sort.SliceStable(order, func(i, j int) bool {
			return state.LocalProjects[order[i]].UpdatedAt > state.LocalProjects[order[j]].UpdatedAt
		})
	}

	seen := make(map[string]struct{}, len(order))
	projects := make([]core.AgentProjectInfo, 0, len(order))
	for _, id := range order {
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		persisted, ok := state.LocalProjects[id]
		if !ok || len(persisted.RootPaths) == 0 {
			continue
		}
		root := normalizeDesktopRoot(persisted.RootPaths[0])
		if root == "" {
			continue
		}
		name := normalizeDesktopTitle(persisted.Name)
		if name == "Untitled" {
			name = filepath.Base(root)
		}
		project := core.AgentProjectInfo{
			ID:         firstNonEmpty(strings.TrimSpace(persisted.ID), id),
			Name:       name,
			RootPath:   root,
			ModifiedAt: unixTime(persisted.UpdatedAt),
		}
		chats, chatErr := listCodexDesktopChats(ctx, db, root)
		if chatErr != nil {
			return nil, chatErr
		}
		project.ChatCount = len(chats)
		if len(chats) > 0 && chats[0].ModifiedAt.After(project.ModifiedAt) {
			project.ModifiedAt = chats[0].ModifiedAt
		}
		projects = append(projects, project)
	}
	return projects, nil
}

func readCodexGlobalState(codexHome string) (*codexGlobalState, error) {
	home := resolveCodexHomeDir(codexHome)
	paths := []string{
		filepath.Join(home, ".codex-global-state.json"),
		filepath.Join(home, ".codex-global-state.json.bak"),
	}
	var lastErr error
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				lastErr = fmt.Errorf("codex: read Desktop sidebar state: %w", err)
			}
			continue
		}
		var state codexGlobalState
		if err := json.Unmarshal(data, &state); err != nil {
			lastErr = fmt.Errorf("codex: parse Desktop sidebar state: %w", err)
			continue
		}
		return &state, nil
	}
	return nil, lastErr
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// ListProjectChats returns only top-level user chats that Codex Desktop owns.
// In current Codex data, Desktop-created threads use source="vscode" while
// CLI/app-server executions use source="exec" and internal workers encode a
// subagent object. Keeping the source filter here makes the result match the
// Desktop sidebar instead of exposing implementation records.
func (a *Agent) ListProjectChats(ctx context.Context, rootPath string) ([]core.AgentChatInfo, error) {
	a.mu.RLock()
	codexHome := a.codexHome
	a.mu.RUnlock()

	db, err := openCodexStateDB(ctx, codexHome)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return listCodexDesktopChats(ctx, db, rootPath)
}

func openCodexStateDB(ctx context.Context, explicitHome string) (*sql.DB, error) {
	home := resolveCodexHomeDir(explicitHome)
	paths := []string{
		filepath.Join(home, "state_5.sqlite"),
		filepath.Join(home, "sqlite", "state_5.sqlite"),
	}

	var dbPath string
	for _, candidate := range paths {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			dbPath = candidate
			break
		}
	}
	if dbPath == "" {
		return nil, fmt.Errorf("codex: state database not found under %s", home)
	}

	dsn := (&url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=ro"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("codex: open state database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("codex: read state database: %w", err)
	}
	return db, nil
}

func listPersistedCodexProjects(ctx context.Context, db *sql.DB) ([]core.AgentProjectInfo, error) {
	hasProjects, err := sqliteTableExists(ctx, db, "projects")
	if err != nil || !hasProjects {
		return nil, err
	}
	hasRoots, err := sqliteTableExists(ctx, db, "project_roots")
	if err != nil || !hasRoots {
		return nil, err
	}

	rows, err := db.QueryContext(ctx, `
		SELECT p.id, p.name, pr.path
		FROM projects p
		JOIN project_roots pr ON pr.project_id = p.id
		WHERE pr.position = (
			SELECT MIN(pr2.position)
			FROM project_roots pr2
			WHERE pr2.project_id = p.id
		)
		ORDER BY p.position ASC`)
	if err != nil {
		return nil, fmt.Errorf("codex: list persisted projects: %w", err)
	}
	defer rows.Close()

	var projects []core.AgentProjectInfo
	for rows.Next() {
		var project core.AgentProjectInfo
		if err := rows.Scan(&project.ID, &project.Name, &project.RootPath); err != nil {
			return nil, fmt.Errorf("codex: scan persisted project: %w", err)
		}
		project.RootPath = normalizeDesktopRoot(project.RootPath)
		if project.RootPath == "" {
			continue
		}
		if strings.TrimSpace(project.Name) == "" {
			project.Name = filepath.Base(project.RootPath)
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("codex: iterate persisted projects: %w", err)
	}
	return projects, nil
}

func listCWDGroupedCodexProjects(ctx context.Context, db *sql.DB) ([]core.AgentProjectInfo, error) {
	columns, err := sqliteTableColumns(ctx, db, "threads")
	if err != nil {
		return nil, err
	}
	if !columns["cwd"] || !columns["source"] || !columns["updated_at"] {
		return nil, fmt.Errorf("codex: threads table is missing project index columns")
	}

	updatedExpr := "updated_at"
	if columns["recency_at"] {
		updatedExpr = "COALESCE(NULLIF(recency_at, 0), updated_at)"
	}
	where := desktopThreadWhere(columns)
	query := fmt.Sprintf(`
		SELECT cwd, COUNT(*), MAX(%s)
		FROM threads
		WHERE %s AND cwd <> ''
		GROUP BY cwd
		ORDER BY MAX(%s) DESC`, updatedExpr, where, updatedExpr)

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("codex: group desktop projects: %w", err)
	}
	defer rows.Close()

	var projects []core.AgentProjectInfo
	for rows.Next() {
		var root string
		var count int
		var modified int64
		if err := rows.Scan(&root, &count, &modified); err != nil {
			return nil, fmt.Errorf("codex: scan grouped project: %w", err)
		}
		root = normalizeDesktopRoot(root)
		if root == "" {
			continue
		}
		projects = append(projects, core.AgentProjectInfo{
			ID:         "cwd:" + root,
			Name:       filepath.Base(root),
			RootPath:   root,
			ChatCount:  count,
			ModifiedAt: unixTime(modified),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("codex: iterate grouped projects: %w", err)
	}
	disambiguateProjectNames(projects)
	return projects, nil
}

func listCodexDesktopChats(ctx context.Context, db *sql.DB, rootPath string) ([]core.AgentChatInfo, error) {
	columns, err := sqliteTableColumns(ctx, db, "threads")
	if err != nil {
		return nil, err
	}
	for _, required := range []string{"id", "cwd", "source", "created_at", "updated_at"} {
		if !columns[required] {
			return nil, fmt.Errorf("codex: threads table is missing %s", required)
		}
	}

	titleExpr := "''"
	for _, column := range []string{"name", "title", "first_user_message", "preview"} {
		if columns[column] {
			if titleExpr == "''" {
				titleExpr = fmt.Sprintf("NULLIF(%s, '')", column)
			} else {
				titleExpr = fmt.Sprintf("COALESCE(%s, NULLIF(%s, ''))", titleExpr, column)
			}
		}
	}
	titleExpr = fmt.Sprintf("COALESCE(%s, 'Untitled')", titleExpr)
	updatedExpr := "updated_at"
	if columns["recency_at"] {
		updatedExpr = "COALESCE(NULLIF(recency_at, 0), updated_at)"
	}
	query := fmt.Sprintf(`
		SELECT id, %s, created_at, %s
		FROM threads
		WHERE %s AND cwd = ?
		ORDER BY %s DESC`, titleExpr, updatedExpr, desktopThreadWhere(columns), updatedExpr)

	rows, err := db.QueryContext(ctx, query, normalizeDesktopRoot(rootPath))
	if err != nil {
		return nil, fmt.Errorf("codex: list desktop chats: %w", err)
	}
	defer rows.Close()

	var chats []core.AgentChatInfo
	for rows.Next() {
		var chat core.AgentChatInfo
		var created, modified int64
		if err := rows.Scan(&chat.ID, &chat.Title, &created, &modified); err != nil {
			return nil, fmt.Errorf("codex: scan desktop chat: %w", err)
		}
		chat.RootPath = normalizeDesktopRoot(rootPath)
		chat.ProjectID = "cwd:" + chat.RootPath
		chat.Title = normalizeDesktopTitle(chat.Title)
		chat.CreatedAt = unixTime(created)
		chat.ModifiedAt = unixTime(modified)
		chats = append(chats, chat)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("codex: iterate desktop chats: %w", err)
	}
	return chats, nil
}

func desktopThreadWhere(columns map[string]bool) string {
	parts := []string{"source = '" + codexDesktopSource + "'"}
	if columns["archived"] {
		parts = append(parts, "archived = 0")
	}
	if columns["thread_source"] {
		parts = append(parts, "(thread_source IS NULL OR thread_source = '' OR thread_source = 'user')")
	}
	return strings.Join(parts, " AND ")
}

func sqliteTableExists(ctx context.Context, db *sql.DB, table string) (bool, error) {
	var count int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table,
	).Scan(&count); err != nil {
		return false, fmt.Errorf("codex: inspect table %s: %w", table, err)
	}
	return count > 0, nil
}

func sqliteTableColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, fmt.Errorf("codex: inspect columns for %s: %w", table, err)
	}
	defer rows.Close()

	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			return nil, fmt.Errorf("codex: scan columns for %s: %w", table, err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("codex: iterate columns for %s: %w", table, err)
	}
	if len(columns) == 0 {
		return nil, fmt.Errorf("codex: table %s not found", table)
	}
	return columns, nil
}

func normalizeDesktopRoot(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err == nil {
		path = abs
	}
	return filepath.Clean(path)
}

func normalizeDesktopTitle(title string) string {
	title = strings.Join(strings.Fields(strings.ReplaceAll(title, "\x00", "")), " ")
	if title == "" {
		return "Untitled"
	}
	return title
}

func unixTime(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	// Some Codex migrations added *_ms columns while older fields remain
	// seconds. Be defensive if a future schema writes milliseconds here.
	if value > 10_000_000_000 {
		return time.UnixMilli(value)
	}
	return time.Unix(value, 0)
}

func disambiguateProjectNames(projects []core.AgentProjectInfo) {
	counts := make(map[string]int, len(projects))
	for _, project := range projects {
		counts[strings.ToLower(project.Name)]++
	}
	for i := range projects {
		if counts[strings.ToLower(projects[i].Name)] < 2 {
			continue
		}
		parent := filepath.Base(filepath.Dir(projects[i].RootPath))
		if parent != "." && parent != string(filepath.Separator) && parent != "" {
			projects[i].Name += " — " + parent
		}
	}
	sort.SliceStable(projects, func(i, j int) bool {
		return projects[i].ModifiedAt.After(projects[j].ModifiedAt)
	})
}
