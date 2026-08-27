package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/chenhg5/cc-connect/core"
)

type desktopHistoryCache struct {
	mu           sync.Mutex
	path         string
	offset       int64
	observedSize int64
	modifiedAt   time.Time
	entries      []desktopHistoryEntry
	settledTurns map[string]bool
	currentTurn  string
	running      bool
	lastAccess   time.Time
}

const (
	desktopHistoryCacheMax = 64
	desktopHistoryCacheTTL = 30 * time.Minute
)

type desktopHistoryEntry struct {
	entry  core.HistoryEntry
	phase  string
	turnID string
}

// GetProjectChatHistoryPage returns a pull-based view of a Codex Desktop
// rollout. The first read streams the log once; explicit refreshes parse only
// complete lines appended since the previous read.
func (a *Agent) GetProjectChatHistoryPage(ctx context.Context, chatID string, page, pageSize int, refresh bool) (core.AgentChatHistoryPage, error) {
	a.mu.RLock()
	backend := a.backend
	codexHome := a.codexHome
	a.mu.RUnlock()
	if backend != "desktop" {
		return core.AgentChatHistoryPage{}, core.ErrNotSupported
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return core.AgentChatHistoryPage{}, errors.New("codex: Desktop chat id is empty")
	}
	if pageSize <= 0 {
		pageSize = 6
	}

	record, err := newCodexDesktopThreadStore(codexHome).Lookup(ctx, chatID)
	if err != nil {
		return core.AgentChatHistoryPage{}, err
	}

	a.historyMu.Lock()
	if a.desktopHistory == nil {
		a.desktopHistory = make(map[string]*desktopHistoryCache)
	}
	now := time.Now()
	pruneDesktopHistoryCaches(a.desktopHistory, chatID, now)
	cache := a.desktopHistory[chatID]
	if cache == nil || cache.path != record.RolloutPath {
		cache = &desktopHistoryCache{path: record.RolloutPath, lastAccess: now}
		a.desktopHistory[chatID] = cache
		refresh = true
	}
	cache.lastAccess = now
	a.historyMu.Unlock()

	cache.mu.Lock()
	defer cache.mu.Unlock()
	if refresh {
		if err := refreshDesktopHistoryCache(ctx, cache); err != nil {
			return core.AgentChatHistoryPage{}, err
		}
	}

	visibleEntries := visibleDesktopHistoryEntries(cache)
	totalEntries := len(visibleEntries)
	totalPages := 0
	if totalEntries > 0 {
		totalPages = (totalEntries + pageSize - 1) / pageSize
	}
	if page <= 0 || page > totalPages {
		page = totalPages
	}
	var entries []core.HistoryEntry
	if page > 0 {
		start := (page - 1) * pageSize
		end := start + pageSize
		if end > totalEntries {
			end = totalEntries
		}
		entries = append(entries, visibleEntries[start:end]...)
	}
	return core.AgentChatHistoryPage{
		Entries:      entries,
		Page:         page,
		TotalPages:   totalPages,
		TotalEntries: totalEntries,
		Running:      cache.running,
		UpdatedAt:    cache.modifiedAt,
	}, nil
}

func pruneDesktopHistoryCaches(caches map[string]*desktopHistoryCache, keepID string, now time.Time) {
	for id, cache := range caches {
		if id == keepID || cache == nil {
			continue
		}
		if !cache.lastAccess.IsZero() && now.Sub(cache.lastAccess) > desktopHistoryCacheTTL {
			delete(caches, id)
		}
	}
	limit := desktopHistoryCacheMax
	if _, exists := caches[keepID]; !exists {
		limit--
	}
	for len(caches) > limit {
		oldestID := ""
		var oldest time.Time
		for id, cache := range caches {
			if id == keepID || cache == nil {
				continue
			}
			if oldestID == "" || cache.lastAccess.Before(oldest) {
				oldestID = id
				oldest = cache.lastAccess
			}
		}
		if oldestID == "" {
			return
		}
		delete(caches, oldestID)
	}
}

func refreshDesktopHistoryCache(ctx context.Context, cache *desktopHistoryCache) error {
	info, err := os.Stat(cache.path)
	if err != nil {
		return fmt.Errorf("read Codex Desktop conversation log %s: %w", cache.path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("Codex Desktop conversation log is a directory: %s", cache.path)
	}
	if info.Size() < cache.observedSize {
		cache.offset = 0
		cache.observedSize = 0
		cache.entries = nil
		cache.settledTurns = nil
		cache.currentTurn = ""
		cache.running = false
	}
	if info.Size() == cache.observedSize {
		cache.modifiedAt = info.ModTime()
		return nil
	}

	f, err := os.Open(cache.path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(cache.offset, io.SeekStart); err != nil {
		return fmt.Errorf("seek Codex Desktop conversation log: %w", err)
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		lineStart := cache.offset
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			cache.offset += int64(len(line))
			parseDesktopHistoryLine(line, cache)
		} else {
			cache.offset = lineStart
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return fmt.Errorf("read Codex Desktop conversation log: %w", readErr)
		}
	}
	if latest, statErr := f.Stat(); statErr == nil {
		cache.observedSize = latest.Size()
		cache.modifiedAt = latest.ModTime()
	} else {
		cache.observedSize = info.Size()
		cache.modifiedAt = info.ModTime()
	}
	return nil
}

func parseDesktopHistoryLine(line []byte, cache *desktopHistoryCache) {
	var raw struct {
		Timestamp string          `json:"timestamp"`
		Type      string          `json:"type"`
		Payload   json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(line, &raw) != nil {
		return
	}
	if raw.Type == "event_msg" {
		var event struct {
			Type   string `json:"type"`
			TurnID string `json:"turn_id"`
		}
		if json.Unmarshal(raw.Payload, &event) == nil {
			switch event.Type {
			case "task_started":
				cache.running = true
				cache.currentTurn = strings.TrimSpace(event.TurnID)
			case "task_complete":
				cache.running = false
				settleDesktopHistoryTurn(cache, event.TurnID)
			case "turn_aborted":
				cache.running = false
				cache.currentTurn = ""
			}
		}
		return
	}
	if raw.Type != "response_item" {
		return
	}

	var item struct {
		ID      string `json:"id"`
		Role    string `json:"role"`
		Phase   string `json:"phase"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Metadata struct {
			TurnID string `json:"turn_id"`
		} `json:"internal_chat_message_metadata_passthrough"`
	}
	if json.Unmarshal(raw.Payload, &item) != nil {
		return
	}
	timestamp, _ := time.Parse(time.RFC3339Nano, raw.Timestamp)
	turnID := strings.TrimSpace(item.Metadata.TurnID)
	if turnID == "" {
		turnID = cache.currentTurn
	}
	phase := strings.TrimSpace(item.Phase)
	for _, content := range item.Content {
		var role string
		switch {
		case item.Role == "user" && content.Type == "input_text" && isUserPrompt(content.Text):
			role = "user"
			cache.running = true
		case item.Role == "assistant" && content.Type == "output_text" && strings.TrimSpace(content.Text) != "":
			role = "assistant"
		default:
			continue
		}
		cache.entries = append(cache.entries, desktopHistoryEntry{
			entry: core.HistoryEntry{
				Role: role, Content: content.Text, Timestamp: timestamp,
				ID: strings.TrimSpace(item.ID), TurnID: turnID,
			},
			phase: phase, turnID: turnID,
		})
	}
	if item.Role == "assistant" && phase == "final_answer" {
		settleDesktopHistoryTurn(cache, turnID)
	}
}

func settleDesktopHistoryTurn(cache *desktopHistoryCache, turnID string) {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		turnID = cache.currentTurn
	}
	if turnID != "" {
		if cache.settledTurns == nil {
			cache.settledTurns = make(map[string]bool)
		}
		cache.settledTurns[turnID] = true
	}
	if cache.currentTurn == turnID {
		cache.currentTurn = ""
	}
}

func visibleDesktopHistoryEntries(cache *desktopHistoryCache) []core.HistoryEntry {
	entries := make([]core.HistoryEntry, 0, len(cache.entries))
	for _, candidate := range cache.entries {
		if candidate.phase == "commentary" && candidate.turnID != "" && cache.settledTurns[candidate.turnID] {
			continue
		}
		entries = append(entries, candidate.entry)
	}
	return entries
}
