// Package icon embeds the SquadVoice application icon (the same multi-size
// .ico that is linked into the executable as resource 1), so the tray can
// draw state badges on top of it at run time.
package icon

import _ "embed"

// ICO is assets/icon/icon.ico: 32-bit icons from 16 to 256 px.
//
//go:embed icon.ico
var ICO []byte
