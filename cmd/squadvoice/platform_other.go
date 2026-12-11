//go:build !windows

package main

import "runtime/debug"

func singleInstance() (func(), bool) { return func() {}, true }
func focusExisting(string)           {}
func setDPIAware()                   {}
func msgBox(title, text string)      {}
func trimMemory()                    { debug.FreeOSMemory() }
