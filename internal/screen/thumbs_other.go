//go:build !windows

package screen

import "image"

// Thumbnail is not supported here.
func Thumbnail(src Source, maxW, maxH int) (*image.RGBA, error) { return nil, ErrUnsupported }

// Icon is not supported here.
func Icon(src Source, size int) (*image.RGBA, error) { return nil, ErrUnsupported }
