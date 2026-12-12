// Package vcodec implements H.264 encoding and decoding for screen sharing
// with Windows Media Foundation, called from pure Go (no cgo).
//
// Encoder prefers a hardware encoder on the same GPU as the captured screen
// and falls back to the Microsoft software encoder. Decoder wraps the Microsoft
// H.264 decoder and bounds the stream size, since it processes data from other
// participants. NV12ToRGBA converts decoded pictures for display.
//
// The Media Foundation parts live in *_windows.go files; the bitstream helpers
// and the colour conversion are portable and tested everywhere.
package vcodec
