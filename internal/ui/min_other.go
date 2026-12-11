//go:build !windows

package ui

import "gioui.org/io/event"

type winRect struct{ L, T, R, B int32 }

func viewHandle(event.Event) (uintptr, bool) { return 0, false }
func iconic(uintptr) bool                    { return false }
func foreground(uintptr) bool                { return true }
func (a *App) rememberRect()                 {}
func (a *App) restoreRect()                  {}
func (a *App) Raise()                        {}
