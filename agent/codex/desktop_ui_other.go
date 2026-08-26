//go:build !darwin

package codex

import (
	"fmt"
)

func newCodexDesktopUI() (codexDesktopUI, error) {
	return nil, fmt.Errorf("Codex Desktop backend currently requires macOS")
}
