// Package vstream implements the transport layer for SquadVoice screen
// sharing: fragmentation of encoded video access units into datagram-sized
// packets, loss repair and in-order reassembly on the viewer, sender side
// adaptive bitrate control and a send pacer.
//
// The package is pure Go with no platform dependencies and no goroutines.
// Every type that depends on time takes the current time as an argument, so
// behaviour is deterministic and testable without sleeping. None of the types
// are safe for concurrent use; callers serialise access (typically one
// goroutine per stream).
//
// The package deliberately does not import the wire protocol package. Packet
// mirrors the wire header fields and the integrator maps between the two.
package vstream
