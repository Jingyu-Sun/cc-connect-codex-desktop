//go:build darwin

package codex

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestDesktopSubmitJavaScriptDoesNotEmbedRawPrompt(t *testing.T) {
	prompt := "你好\n'); alert('injected') //"
	javascript := desktopSubmitJavaScript(prompt)
	if strings.Contains(javascript, prompt) || strings.Contains(javascript, "alert('injected')") {
		t.Fatalf("generated JavaScript embeds raw prompt: %s", javascript)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(prompt))
	if !strings.Contains(javascript, encoded) {
		t.Fatalf("generated JavaScript does not contain encoded prompt")
	}
	if !strings.Contains(javascript, "return 'filled'") {
		t.Fatal("generated JavaScript does not stage input before submitting")
	}
	if !strings.Contains(javascript, "stop|cancel|停止|取消") {
		t.Fatal("generated JavaScript does not exclude stop/cancel controls")
	}
}

func TestEscapeAppleScriptString(t *testing.T) {
	got := escapeAppleScriptString("a\\b\"c\nd")
	want := `a\\b\"c\nd`
	if got != want {
		t.Fatalf("escapeAppleScriptString() = %q, want %q", got, want)
	}
}
