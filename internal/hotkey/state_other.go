//go:build !windows

package hotkey

// SystemKeyState is only implemented on Windows.
func SystemKeyState(vk uint8) bool { return false }
