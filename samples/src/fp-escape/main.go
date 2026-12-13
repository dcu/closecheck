// Package main has closers that escape the function: whoever receives them
// is responsible for closing them, so none of these should be reported.
package main

import (
	"io"
	"net/http"
	"os"
)

type session struct {
	log  *os.File
	body io.ReadCloser
}

func (s *session) Close() error {
	_ = s.body.Close()

	return s.log.Close()
}

// stored in a struct literal (a false positive seen in the wild)
func newSession() *session {
	queryFile, err := os.Create("/tmp/query.txt")
	if err != nil {
		panic(err)
	}

	_, _ = queryFile.WriteString("hello")

	s := &session{
		log: queryFile,
	}

	return s
}

// stored in a field after creation
func (s *session) open() {
	res, _ := http.Get("https://example.com")
	s.body = res.Body
}

// stored in a positional struct literal, a slice and a map
func collect() ([]io.Closer, map[string]io.Closer, session) {
	a, _ := os.Open("a")
	b, _ := os.Open("b")
	c, _ := os.Open("c")

	return []io.Closer{a}, map[string]io.Closer{"b": b}, session{c, nil}
}

// appended, sent on a channel, stored in a map
func fanout(ch chan<- io.Closer, m map[string]*os.File) []*os.File {
	var files []*os.File

	f1, _ := os.Open("1")
	files = append(files, f1)

	f2, _ := os.Open("2")
	ch <- f2

	f3, _ := os.Open("3")
	m["3"] = f3

	return files
}

// a named result is returned to the caller
func openNamed(path string) (f *os.File, err error) {
	f, err = os.Open(path)
	if err != nil {
		return
	}

	return
}

var globalFile *os.File

// a package-level variable outlives the function
func openGlobal() {
	globalFile, _ = os.Open("global")
}

// its address is taken
func openPointer(dst **os.File) {
	f, _ := os.Open("p")
	p := &f
	*dst = *p
}

func main() {
	s := newSession()
	defer s.Close()

	s.open()
	_, _, _ = collect()
	_ = fanout(nil, nil)

	f, _ := openNamed("x")
	defer f.Close()

	openGlobal()

	var dst *os.File
	openPointer(&dst)
}
