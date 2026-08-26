//go:build !linux && !darwin

package daemon

// CheckLinger is a stub for platforms other than Linux and macOS. macOS has
// its launchd-specific implementation in launchd.go.
func CheckLinger() (enabled bool, user string) {
	return true, ""
}
