package ui

import "squadvoice/internal/screen"

// excludeCapture hides one of our windows from screen capture, so a share of
// the whole screen never shows the share's own windows (and viewers do not
// see themselves in a hall of mirrors). Older Windows versions cannot do it;
// the windows are then simply visible, which is harmless.
func excludeCapture(hwnd uintptr) { _ = screen.ExcludeFromCapture(hwnd) }
