// Package hotkey polls the keyboard and mouse buttons for the few bindings
// SquadVoice needs. It deliberately uses GetAsyncKeyState polling rather than
// hooks or RegisterHotKey, so the game keeps receiving the keys.
package hotkey

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Action is something a binding triggers.
type Action int

// Actions.
const (
	ActionPTT Action = iota
	ActionMute
	ActionDeafen
	ActionShare // toggles screen sharing
	NumActions
)

func (a Action) String() string {
	switch a {
	case ActionPTT:
		return "Push-to-talk"
	case ActionMute:
		return "Mute"
	case ActionDeafen:
		return "Deafen"
	case ActionShare:
		return "Share screen"
	}
	return "?"
}

// Modifier bits of a Binding.
const (
	ModCtrl uint8 = 1 << iota
	ModShift
	ModAlt
)

// Virtual key codes used here.
const (
	VKLButton  = 0x01
	VKRButton  = 0x02
	VKMButton  = 0x04
	VKXButton1 = 0x05
	VKXButton2 = 0x06
	VKEscape   = 0x1B
	VKShift    = 0x10
	VKControl  = 0x11
	VKMenu     = 0x12
)

// Binding is a key or mouse button plus required modifiers. The zero value is
// unbound.
type Binding struct {
	Key  uint8 `json:"key"`
	Mods uint8 `json:"mods"`
}

// IsZero reports whether the binding is unset.
func (b Binding) IsZero() bool { return b.Key == 0 }

// Defaults per the user guide.
var (
	DefaultPTT    = Binding{Key: VKXButton1}
	DefaultMute   = Binding{Key: 'M', Mods: ModCtrl | ModShift}
	DefaultDeafen = Binding{Key: 'D', Mods: ModCtrl | ModShift}
)

// String renders the binding for the UI, for example "Ctrl+Shift+M".
func (b Binding) String() string {
	if b.IsZero() {
		return "Not set"
	}
	var parts []string
	if b.Mods&ModCtrl != 0 {
		parts = append(parts, "Ctrl")
	}
	if b.Mods&ModShift != 0 {
		parts = append(parts, "Shift")
	}
	if b.Mods&ModAlt != 0 {
		parts = append(parts, "Alt")
	}
	parts = append(parts, KeyName(b.Key))
	return strings.Join(parts, "+")
}

var namedKeys = map[uint8]string{
	VKMButton: "Mouse3", VKXButton1: "Mouse4", VKXButton2: "Mouse5",
	0x08: "Backspace", 0x09: "Tab", 0x0D: "Enter", 0x13: "Pause", 0x14: "CapsLock", 0x1B: "Esc",
	0x20: "Space", 0x21: "PageUp", 0x22: "PageDown", 0x23: "End", 0x24: "Home",
	0x25: "Left", 0x26: "Up", 0x27: "Right", 0x28: "Down",
	0xA0: "Left Shift", 0xA1: "Right Shift", 0xA2: "Left Ctrl", 0xA3: "Right Ctrl", 0xA4: "Left Alt", 0xA5: "Right Alt",
	0x2C: "PrintScreen", 0x2D: "Insert", 0x2E: "Delete",
	0x6A: "Num*", 0x6B: "Num+", 0x6D: "Num-", 0x6E: "Num.", 0x6F: "Num/",
	0x90: "NumLock", 0x91: "ScrollLock",
	0xBA: ";", 0xBB: "=", 0xBC: ",", 0xBD: "-", 0xBE: ".", 0xBF: "/", 0xC0: "`",
	0xDB: "[", 0xDC: "\\", 0xDD: "]", 0xDE: "'",
}

// KeyName returns a human-readable name for a virtual key code.
func KeyName(vk uint8) string {
	switch {
	case vk >= '0' && vk <= '9', vk >= 'A' && vk <= 'Z':
		return string(rune(vk))
	case vk >= 0x60 && vk <= 0x69:
		return fmt.Sprintf("Num%d", vk-0x60)
	case vk >= 0x70 && vk <= 0x87:
		return fmt.Sprintf("F%d", vk-0x6F)
	}
	if n, ok := namedKeys[vk]; ok {
		return n
	}
	return fmt.Sprintf("Key 0x%02X", vk)
}

// Bindable reports whether vk is a key that can be bound: a named key, but
// not the primary mouse buttons (they are used to operate the UI).
func Bindable(vk uint8) bool {
	if vk == VKLButton || vk == VKRButton {
		return false
	}
	return !strings.HasPrefix(KeyName(vk), "Key 0x")
}

// UnmarshalJSON decodes into a zero Binding first. Without this, decoding into
// a struct that already holds a default would keep the default's modifiers
// when the file has none (for example a plain "V" saved by older versions).
func (b *Binding) UnmarshalJSON(data []byte) error {
	type plain Binding
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*b = Binding(p)
	return nil
}
