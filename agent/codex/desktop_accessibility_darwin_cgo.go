//go:build darwin && cgo

package codex

/*
#cgo LDFLAGS: -framework AppKit -framework ApplicationServices
#include <stdlib.h>

int ccCodexAccessibilitySubmit(const char *message, int composer_known_empty, char **detail);
int ccCodexAccessibilityProbe(char **detail);
int ccCodexAccessibilitySelectionProbe(char **detail);
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

var (
	errDesktopAccessibilityPermission = errors.New("Codex Desktop message sending needs macOS Accessibility permission")
	errDesktopAccessibilityDraft      = errors.New("Codex Desktop composer contains an unsent draft")
)

func submitCodexDesktopAccessibility(prompt string, composerKnownEmpty bool) (string, error) {
	message := C.CString(prompt)
	defer C.free(unsafe.Pointer(message))
	var detail *C.char
	knownEmpty := C.int(0)
	if composerKnownEmpty {
		knownEmpty = 1
	}
	status := int(C.ccCodexAccessibilitySubmit(message, knownEmpty, &detail))
	if detail != nil {
		defer C.free(unsafe.Pointer(detail))
	}
	result := C.GoString(detail)
	switch status {
	case 0:
		return result, nil
	case 1:
		return result, fmt.Errorf("%w; enable cc-connect-codex-feishu in System Settings > Privacy & Security > Accessibility, then restart the service", errDesktopAccessibilityPermission)
	case 5:
		return result, fmt.Errorf("%w (%s); clear it in Codex Desktop before sending from Feishu", errDesktopAccessibilityDraft, result)
	default:
		return result, fmt.Errorf("Codex Desktop Accessibility composer was not ready (%s)", result)
	}
}

// DesktopAccessibilityProbe returns metadata only: roles, geometry, string
// lengths, and attribute names. It never returns UI text values.
func DesktopAccessibilityProbe() (string, error) {
	var detail *C.char
	status := int(C.ccCodexAccessibilityProbe(&detail))
	if detail != nil {
		defer C.free(unsafe.Pointer(detail))
	}
	result := C.GoString(detail)
	if status != 0 {
		return result, fmt.Errorf("Codex Desktop Accessibility probe failed (%s)", result)
	}
	return result, nil
}

// DesktopAccessibilitySubmit is an internal troubleshooting hook. Normal
// message delivery goes through desktopSession so the target thread is opened
// and its rollout observer remains attached.
func DesktopAccessibilitySubmit(prompt string) (string, error) {
	return submitCodexDesktopAccessibility(prompt, true)
}

func DesktopAccessibilitySelectionProbe() (string, error) {
	var detail *C.char
	status := int(C.ccCodexAccessibilitySelectionProbe(&detail))
	if detail != nil {
		defer C.free(unsafe.Pointer(detail))
	}
	result := C.GoString(detail)
	if status != 0 {
		return result, fmt.Errorf("Codex Desktop selection probe failed (%s)", result)
	}
	return result, nil
}
