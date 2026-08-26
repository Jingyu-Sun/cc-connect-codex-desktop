//go:build darwin

package codex

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

const desktopComposerTimeout = 15 * time.Second

const desktopDeepLinkSettleDelay = time.Second

type macCodexDesktopUI struct{}

func newCodexDesktopUI() (codexDesktopUI, error) {
	for _, command := range []string{"open", "osascript"} {
		if _, err := exec.LookPath(command); err != nil {
			return nil, fmt.Errorf("Codex Desktop control requires macOS %s: %w", command, err)
		}
	}
	return &macCodexDesktopUI{}, nil
}

func (ui *macCodexDesktopUI) OpenThread(ctx context.Context, threadID string) error {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return fmt.Errorf("empty Codex Desktop chat id")
	}
	deepLink := (&url.URL{Scheme: "codex", Host: "threads", Path: "/" + threadID}).String()
	return openCodexDeepLink(ctx, deepLink)
}

func (ui *macCodexDesktopUI) OpenNew(ctx context.Context, rootPath string) error {
	query := url.Values{}
	query.Set("path", normalizeDesktopRoot(rootPath))
	deepLink := (&url.URL{Scheme: "codex", Host: "new", RawQuery: query.Encode()}).String()
	return openCodexDeepLink(ctx, deepLink)
}

func openCodexDeepLink(ctx context.Context, deepLink string) error {
	// Codex focuses the composer when it handles a deep link. Opening in the
	// foreground is also required by the guarded Accessibility fallback used by
	// Electron builds that do not expose BrowserWindow objects to AppleScript.
	cmd := exec.CommandContext(ctx, "open", deepLink)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("open %s: %w (%s)", deepLink, err, strings.TrimSpace(string(output)))
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(desktopDeepLinkSettleDelay):
		return nil
	}
}

func (ui *macCodexDesktopUI) Submit(ctx context.Context, prompt string, composerKnownEmpty bool) error {
	deadline := time.NewTimer(desktopComposerTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var lastResult string
	accessibilityMayReplaceComposer := composerKnownEmpty
	for {
		result, err := executeCodexDesktopJavaScript(ctx, desktopSubmitJavaScript(prompt))
		if err == nil {
			lastResult = strings.TrimSpace(result)
			if strings.HasPrefix(lastResult, "submitted") {
				return nil
			}
			// The JavaScript path deliberately stages the message first and may
			// lose access to the BrowserWindow before the next retry. Once it
			// reports "filled", Accessibility is seeing our own staged message,
			// not an unrelated unsent user draft.
			if lastResult == "filled" {
				accessibilityMayReplaceComposer = true
			}
		} else {
			lastResult = err.Error()
		}

		// Current Electron releases advertise Chromium's AppleScript suite but
		// expose zero BrowserWindow objects. In that case use native macOS
		// Accessibility, guarded by frontmost bundle, focused role, and existing
		// draft checks before posting any keyboard event.
		if lastResult == "no-window" || isAppleEventsPermissionError(lastResult) {
			accessibilityResult, accessibilityErr := submitCodexDesktopAccessibility(prompt, accessibilityMayReplaceComposer)
			if accessibilityErr == nil {
				return nil
			}
			lastResult = accessibilityResult
			if errors.Is(accessibilityErr, errDesktopAccessibilityPermission) ||
				errors.Is(accessibilityErr, errDesktopAccessibilityDraft) {
				return accessibilityErr
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("Codex Desktop composer was not ready (%s)", lastResult)
		case <-ticker.C:
		}
	}
}

func executeCodexDesktopJavaScript(ctx context.Context, javascript string) (string, error) {
	script := `tell application id "com.openai.codex"
if (count of windows) is 0 then return "no-window"
set targetTab to active tab of front window
return execute targetTab javascript "` + escapeAppleScriptString(javascript) + `"
end tell`
	cmd := exec.CommandContext(ctx, "osascript")
	cmd.Stdin = strings.NewReader(script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("execute Codex Desktop script: %w (%s)", err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)), nil
}

func desktopSubmitJavaScript(prompt string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(prompt))
	return `(()=>{` +
		`const raw=atob('` + encoded + `');` +
		`const bytes=Uint8Array.from(raw,c=>c.charCodeAt(0));` +
		`const message=new TextDecoder().decode(bytes);` +
		`const visible=e=>{const r=e.getBoundingClientRect();const s=getComputedStyle(e);return r.width>0&&r.height>0&&s.visibility!=='hidden'&&s.display!=='none'};` +
		`const editors=[...document.querySelectorAll('textarea,[contenteditable="true"][role="textbox"],[contenteditable="true"]')].filter(e=>visible(e)&&!e.disabled&&!e.readOnly);` +
		`const score=e=>{const r=e.getBoundingClientRect();const hint=[e.placeholder,e.getAttribute('aria-placeholder'),e.getAttribute('data-placeholder'),e.getAttribute('aria-label')].filter(Boolean).join(' ');let n=e.closest('form')?200:0;n+=/do anything|message chatgpt|work with chatgpt|describe your|ask anything|发送|消息|描述/i.test(hint)?100:0;n+=Math.min(60,r.width/20)+Math.min(40,Math.max(0,r.top)/(Math.max(1,innerHeight))*40);if(e.closest('[data-testid*="magic-edit"],[data-browser-comment-submit]'))n-=500;return n};` +
		`editors.sort((a,b)=>score(a)-score(b));const editor=editors.at(-1);if(!editor)return 'not-ready:no-editor';` +
		`editor.focus();` +
		`const value=()=>editor instanceof HTMLTextAreaElement||editor instanceof HTMLInputElement?editor.value:(editor.innerText||editor.textContent||'');` +
		`const normalized=s=>s.replace(/\r\n/g,'\n').replace(/\n$/,'');` +
		`if(normalized(value())!==normalized(message)){` +
		`if(editor instanceof HTMLTextAreaElement||editor instanceof HTMLInputElement){` +
		`const proto=editor instanceof HTMLTextAreaElement?HTMLTextAreaElement.prototype:HTMLInputElement.prototype;` +
		`const setter=Object.getOwnPropertyDescriptor(proto,'value').set;setter.call(editor,message);` +
		`editor.dispatchEvent(new InputEvent('input',{bubbles:true,inputType:'insertText',data:message}));` +
		`}else{` +
		`const range=document.createRange();range.selectNodeContents(editor);const selection=getSelection();selection.removeAllRanges();selection.addRange(range);` +
		`document.execCommand('insertText',false,message);editor.dispatchEvent(new InputEvent('input',{bubbles:true,inputType:'insertText',data:message}));` +
		`}` +
		`return 'filled';}` +
		`const form=editor.closest('form');const scope=form||editor.parentElement?.parentElement?.parentElement||document;` +
		`const buttons=[...scope.querySelectorAll('button')].filter(visible);` +
		`const label=b=>(b.getAttribute('aria-label')||b.title||b.textContent||'').trim();` +
		`const send=buttons.find(b=>!b.disabled&&!/stop|cancel|停止|取消/i.test(label(b))&&(b.type==='submit'||/send|submit|发送|提交/i.test(label(b))));` +
		`if(send){send.click();return 'submitted:button';}` +
		`if(form&&typeof form.requestSubmit==='function'){form.requestSubmit();return 'submitted:form';}` +
		`const event=new KeyboardEvent('keydown',{key:'Enter',code:'Enter',keyCode:13,which:13,bubbles:true,cancelable:true});editor.dispatchEvent(event);return 'submitted:enter';` +
		`})()`
}

func escapeAppleScriptString(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	value = strings.ReplaceAll(value, "\r", `\r`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	return value
}

func isAppleEventsPermissionError(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "not authorized to send apple events") ||
		strings.Contains(message, "不允许发送 apple 事件") ||
		strings.Contains(message, "javascript through applescript is turned off") ||
		strings.Contains(message, "not permitted")
}
