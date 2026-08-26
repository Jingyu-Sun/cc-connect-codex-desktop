//go:build !darwin

package codex

import "fmt"

func DesktopAccessibilityProbe() (string, error) {
	return "unsupported-platform", fmt.Errorf("Codex Desktop Accessibility probe requires macOS")
}

func DesktopAccessibilitySubmit(string) (string, error) {
	return "unsupported-platform", fmt.Errorf("Codex Desktop Accessibility submit requires macOS")
}

func DesktopAccessibilitySelectionProbe() (string, error) {
	return "unsupported-platform", fmt.Errorf("Codex Desktop Accessibility selection probe requires macOS")
}
