// Package main has test doubles: they hold no resources in test code, but a
// fake in production code may wrap a real one.
package main

import (
	"net"
	"os"
)

type MockConn struct{ net.Conn }

func (m *MockConn) Close() error { return nil }

func NewMockConn() *MockConn { return &MockConn{} }

func newFakeFile() (*os.File, error) { return os.Open("fake") }

// production code: the fake opens a real file
func useFakeInProduction() {
	f, _ := newFakeFile() // want `f \(\*os.File\) was not closed`
	_ = f.Name()
}

func main() {}
