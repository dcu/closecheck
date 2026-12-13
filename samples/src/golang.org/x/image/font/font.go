// Package font is a stub of golang.org/x/image/font for the samples: every
// Face of that module returns nil from Close.
package font

// Face is a font face.
type Face interface {
	Close() error
}

type face struct{}

func (face) Close() error { return nil }

// NewFace returns a face.
func NewFace() Face { return face{} }
