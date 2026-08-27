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
	"time"

	"github.com/chenhg5/cc-connect/core"
)

type desktopHistoryCache struct {
	path         string
	offset       int64
	observedSize int64
	modifiedAt   time.Time
	entries      []core.HistoryEntry
	running      bool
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
	defer a.historyMu.Unlock()
	if a.desktopHistory == nil {
		a.desktopHistory = make(map[string]*desktopHistoryCache)
	}
	cache := a.desktopHistory[chatID]
	if cache == nil || cache.path != record.RolloutPath {
		cache = &desktopHistoryCache{path: record.RolloutPath}
		a.desktopHistory[chatID] = cache
		refresh = true
	}
	if refresh {
		if err := refreshDesktopHistoryCache(ctx, cache); err != nil {
			return core.AgentChatHistoryPage{}, err
		}
	}

	totalEntries := len(cache.entries)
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
		entries = append(entries, cache.entries[start:end]...)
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
			Type string `json:"type"`
		}
		if json.Unmarshal(raw.Payload, &event) == nil {
			switch event.Type {
			case "task_started":
				cache.running = true
			case "task_complete", "turn_aborted":
				cache.running = false
			}
		}
		return
	}
	if raw.Type != "response_item" {
		return
	}

	var item struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw.Payload, &item) != nil {
		return
	}
	timestamp, _ := time.Parse(time.RFC3339Nano, raw.Timestamp)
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
		cache.entries = append(cache.entries, core.HistoryEntry{
			Role: role, Content: content.Text, Timestamp: timestamp,
		})
	}
}
