//go:build darwin && !cgo

package codex

import "errors"

var (
	errDesktopAccessibilityPermission = errors.New("Codex Desktop message sending needs a cgo-enabled macOS build")
	errDesktopAccessibilityDraft      = errors.New("Codex Desktop composer contains an unsent draft")
)

func submitCodexDesktopAccessibility(string, bool) (string, error) {
	return "native-accessibility-unavailable", errDesktopAccessibilityPermission
}

func DesktopAccessibilityProbe() (string, error) {
	return "native-accessibility-unavailable", errDesktopAccessibilityPermission
}

func DesktopAccessibilitySubmit(string) (string, error) {
	return "native-accessibility-unavailable", errDesktopAccessibilityPermission
}

func DesktopAccessibilitySelectionProbe() (string, error) {
	return "native-accessibility-unavailable", errDesktopAccessibilityPermission
}
