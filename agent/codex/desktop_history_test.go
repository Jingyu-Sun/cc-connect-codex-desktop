package codex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRefreshDesktopHistoryCacheParsesOnlyCompleteAppendedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	initial := historyResponseLine("2026-08-27T01:00:00Z", "user", "input_text", "hello") +
		historyEventLineWithTurn("2026-08-27T01:00:01Z", "task_started", "turn-1") +
		historyPhasedResponseLine("2026-08-27T01:00:02Z", "assistant", "output_text", "working", "commentary", "turn-1") +
		`{"timestamp":"2026-08-27T01:00:03Z","type":"response_item","payload":`
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatalf("write rollout: %v", err)
	}
	cache := &desktopHistoryCache{path: path}
	if err := refreshDesktopHistoryCache(context.Background(), cache); err != nil {
		t.Fatalf("initial refresh: %v", err)
	}
	if len(cache.entries) != 2 || cache.entries[0].entry.Content != "hello" || cache.entries[1].entry.Content != "working" {
		t.Fatalf("initial entries = %+v", cache.entries)
	}
	if visible := visibleDesktopHistoryEntries(cache); len(visible) != 2 || visible[1].Content != "working" {
		t.Fatalf("running commentary should be visible: %+v", visible)
	}
	if !cache.running {
		t.Fatal("task_started did not mark history as running")
	}
	partialOffset := cache.offset

	completion := `{"role":"assistant","content":[{"type":"output_text","text":"done"}],"phase":"final_answer","internal_chat_message_metadata_passthrough":{"turn_id":"turn-1"}}}` + "\n" +
		historyEventLineWithTurn("2026-08-27T01:00:04Z", "task_complete", "turn-1")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open rollout for append: %v", err)
	}
	if _, err := f.WriteString(completion); err != nil {
		f.Close()
		t.Fatalf("append rollout: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close rollout: %v", err)
	}
	if err := refreshDesktopHistoryCache(context.Background(), cache); err != nil {
		t.Fatalf("incremental refresh: %v", err)
	}
	if cache.offset <= partialOffset {
		t.Fatalf("cache offset did not advance: before=%d after=%d", partialOffset, cache.offset)
	}
	if len(cache.entries) != 3 || cache.entries[2].entry.Content != "done" {
		t.Fatalf("incremental entries = %+v", cache.entries)
	}
	if visible := visibleDesktopHistoryEntries(cache); len(visible) != 2 || visible[1].Content != "done" {
		t.Fatalf("completed turn should hide commentary and keep final answer: %+v", visible)
	}
	if cache.running {
		t.Fatal("task_complete did not mark history idle")
	}
}

func TestParseDesktopHistoryLineSkipsSystemAndReasoningRecords(t *testing.T) {
	cache := &desktopHistoryCache{}
	lines := []string{
		historyResponseLine("2026-08-27T01:00:00Z", "user", "input_text", "<environment_context>hidden</environment_context>"),
		fmt.Sprintf("%s\n", `{"timestamp":"2026-08-27T01:00:01Z","type":"response_item","payload":{"type":"reasoning","text":"secret"}}`),
		historyResponseLine("2026-08-27T01:00:02Z", "assistant", "output_text", "visible"),
	}
	for _, line := range lines {
		parseDesktopHistoryLine([]byte(line), cache)
	}
	if len(cache.entries) != 1 || cache.entries[0].entry.Content != "visible" {
		t.Fatalf("visible entries = %+v", cache.entries)
	}
}

func TestParseDesktopHistoryLineKeepsCommentaryForAbortedTurn(t *testing.T) {
	cache := &desktopHistoryCache{}
	for _, line := range []string{
		historyEventLineWithTurn("2026-08-27T01:00:00Z", "task_started", "turn-aborted"),
		historyPhasedResponseLine("2026-08-27T01:00:01Z", "assistant", "output_text", "last visible progress", "commentary", "turn-aborted"),
		historyEventLineWithTurn("2026-08-27T01:00:02Z", "turn_aborted", "turn-aborted"),
	} {
		parseDesktopHistoryLine([]byte(line), cache)
	}
	visible := visibleDesktopHistoryEntries(cache)
	if len(visible) != 1 || visible[0].Content != "last visible progress" {
		t.Fatalf("aborted turn should retain its last visible progress: %+v", visible)
	}
	if cache.running {
		t.Fatal("turn_aborted did not mark history idle")
	}
}

func TestPruneDesktopHistoryCachesBoundsAndExpires(t *testing.T) {
	now := time.Now()
	caches := make(map[string]*desktopHistoryCache)
	for i := 0; i < desktopHistoryCacheMax+10; i++ {
		id := fmt.Sprintf("chat-%03d", i)
		caches[id] = &desktopHistoryCache{lastAccess: now.Add(time.Duration(i) * time.Second)}
	}
	caches["expired"] = &desktopHistoryCache{lastAccess: now.Add(-desktopHistoryCacheTTL - time.Second)}
	pruneDesktopHistoryCaches(caches, "chat-073", now)
	if len(caches) > desktopHistoryCacheMax {
		t.Fatalf("cache size = %d, want at most %d", len(caches), desktopHistoryCacheMax)
	}
	if _, ok := caches["expired"]; ok {
		t.Fatal("expired Desktop history cache was retained")
	}
	if _, ok := caches["chat-073"]; !ok {
		t.Fatal("active Desktop history cache was pruned")
	}
}

func TestGetProjectChatHistoryPageRefreshesIncrementallyAndKeepsRequestedPage(t *testing.T) {
	codexHome := t.TempDir()
	rollout := filepath.Join(codexHome, "rollout.jsonl")
	var initial string
	for i := 1; i <= 7; i++ {
		initial += historyResponseLine("2026-08-27T01:00:00Z", "assistant", "output_text", fmt.Sprintf("message-%02d", i))
	}
	if err := os.WriteFile(rollout, []byte(initial), 0o600); err != nil {
		t.Fatalf("write rollout: %v", err)
	}
	db := createDesktopIndexTestDB(t, filepath.Join(codexHome, "state_5.sqlite"), false)
	if _, err := db.Exec(`INSERT INTO threads
		(id, cwd, source, thread_source, title, created_at, updated_at, rollout_path)
		VALUES ('chat-1', '/tmp/project', 'vscode', 'user', 'History chat', 1, 2, ?)`, rollout); err != nil {
		t.Fatalf("insert thread: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close state db: %v", err)
	}

	agent := &Agent{backend: "desktop", codexHome: codexHome}
	latest, err := agent.GetProjectChatHistoryPage(context.Background(), "chat-1", 0, 3, false)
	if err != nil {
		t.Fatalf("initial page: %v", err)
	}
	if latest.Page != 3 || latest.TotalPages != 3 || latest.TotalEntries != 7 || latest.Entries[0].Content != "message-07" {
		t.Fatalf("initial latest page = %+v", latest)
	}

	f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open rollout for append: %v", err)
	}
	if _, err := f.WriteString(historyResponseLine("2026-08-27T01:00:01Z", "assistant", "output_text", "message-08") +
		historyResponseLine("2026-08-27T01:00:02Z", "assistant", "output_text", "message-09")); err != nil {
		f.Close()
		t.Fatalf("append rollout: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close rollout: %v", err)
	}

	cached, err := agent.GetProjectChatHistoryPage(context.Background(), "chat-1", 0, 3, false)
	if err != nil {
		t.Fatalf("cached page: %v", err)
	}
	if cached.TotalEntries != 7 {
		t.Fatalf("non-refresh unexpectedly read appended records: %+v", cached)
	}
	refreshed, err := agent.GetProjectChatHistoryPage(context.Background(), "chat-1", 2, 3, true)
	if err != nil {
		t.Fatalf("refreshed page: %v", err)
	}
	if refreshed.Page != 2 || refreshed.TotalPages != 3 || refreshed.TotalEntries != 9 || refreshed.Entries[0].Content != "message-04" {
		t.Fatalf("refresh did not preserve requested page: %+v", refreshed)
	}
	newLatest, err := agent.GetProjectChatHistoryPage(context.Background(), "chat-1", 0, 3, false)
	if err != nil {
		t.Fatalf("new latest page: %v", err)
	}
	if newLatest.Page != 3 || len(newLatest.Entries) != 3 || newLatest.Entries[2].Content != "message-09" {
		t.Fatalf("new latest page = %+v", newLatest)
	}
}

func historyResponseLine(timestamp, role, contentType, text string) string {
	return fmt.Sprintf("{\"timestamp\":%q,\"type\":\"response_item\",\"payload\":{\"role\":%q,\"content\":[{\"type\":%q,\"text\":%q}]}}\n", timestamp, role, contentType, text)
}

func historyPhasedResponseLine(timestamp, role, contentType, text, phase, turnID string) string {
	return fmt.Sprintf("{\"timestamp\":%q,\"type\":\"response_item\",\"payload\":{\"role\":%q,\"content\":[{\"type\":%q,\"text\":%q}],\"phase\":%q,\"internal_chat_message_metadata_passthrough\":{\"turn_id\":%q}}}\n", timestamp, role, contentType, text, phase, turnID)
}

func historyEventLine(timestamp, eventType string) string {
	return fmt.Sprintf("{\"timestamp\":%q,\"type\":\"event_msg\",\"payload\":{\"type\":%q}}\n", timestamp, eventType)
}

func historyEventLineWithTurn(timestamp, eventType, turnID string) string {
	return fmt.Sprintf("{\"timestamp\":%q,\"type\":\"event_msg\",\"payload\":{\"type\":%q,\"turn_id\":%q}}\n", timestamp, eventType, turnID)
}
