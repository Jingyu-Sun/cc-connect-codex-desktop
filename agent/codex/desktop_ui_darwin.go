//go:build darwin

package codex

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

const desktopDeepLinkSettleDelay = time.Second

type macCodexDesktopUI struct{}

func newCodexDesktopUI() (codexDesktopUI, error) {
	if _, err := exec.LookPath("open"); err != nil {
		return nil, fmt.Errorf("Codex Desktop control requires macOS open: %w", err)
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

func openCodexDeepLink(ctx context.Context, deepLink string) error {
	// Existing-thread IPC normally works without focusing Desktop. This deep
	// link is used only after Desktop reports that no owner is mounted for the
	// selected thread, allowing one retry against the remounted owner.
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
