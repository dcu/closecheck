package main

import "testing"

// test code: test doubles hold no resources
func TestDoubles(t *testing.T) {
	c := NewMockConn()
	_ = c

	f, _ := newFakeFile()
	_ = f
}
