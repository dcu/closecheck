// Package main leaks closers in ways that must be reported.
package main

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// reading the body doesn't close it
func readOnly() {
	res, err := http.Get("https://example.com") // want `res.Body \(io.ReadCloser\) was not closed`
	if err != nil {
		return
	}

	_, _ = io.ReadAll(res.Body)
	_ = json.NewDecoder(res.Body).Decode(nil)
	fmt.Println(res.StatusCode, res)
}

// every leak in a function is reported, not only the first one
func severalLeaks() {
	a, _ := os.Open("a") // want `a \(\*os.File\) was not closed`
	_ = a.Name()

	b, _ := os.Open("b") // want `b \(\*os.File\) was not closed`
	_, _ = b.Stat()
}

// closing another file doesn't close this one
func closesTheWrongOne() {
	f, _ := os.Open("f") // want `f \(\*os.File\) was not closed`
	g, _ := os.Open("g")
	_ = f.Name()
	g.Close()
}

// leaked inside a loop body
func leakInLoop(paths []string) {
	for _, p := range paths {
		f, err := os.Open(p) // want `f \(\*os.File\) was not closed`
		if err != nil {
			continue
		}

		_, _ = f.Stat()
	}
}

// leaked inside a function literal
func TestLeakInSubtest(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		res, err := http.Get("https://example.com") // want `res.Body \(io.ReadCloser\) was not closed`
		if err != nil {
			t.Fatal(err)
		}

		if res.StatusCode != http.StatusOK {
			t.Fail()
		}
	})
}

// leaked in an if statement initializer
func leakInIfInit() {
	if f, err := os.Open("i"); err == nil { // want `f \(\*os.File\) was not closed`
		_ = f.Name()
	}
}

// used in an expression without being closed
func leakInExpression() {
	_, _ = io.ReadAll(get().Body) // want `result of get\(\).Body \(io.ReadCloser\) was not closed`

	name := openFile().Name() // want `result of openFile\(\) \(\*os.File\) was not closed`
	_ = name

	// (*httptest.Server).Close returns nothing: it isn't an io.Closer
	_ = httptest.NewServer(nil).URL
}

func openFile() *os.File {
	f, _ := os.Open("o")

	return f
}

func get() *http.Response {
	res, _ := http.Get("https://example.com")

	return res
}

// wrapped in a reader that can't be closed
func wrapped() io.Reader {
	f, _ := os.Open("w") // want `f \(\*os.File\) was not closed`

	return io.MultiReader(f)
}

// declared with var
func varDecl() {
	var f, err = os.Open("v") // want `f \(\*os.File\) was not closed`
	_, _ = f, err
}

// a helper returns the response with its body open, and callers only check
// the error (seen in the wild)
func makeRequest(method, url string) (*http.Response, error) {
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		return nil, err
	}

	return http.DefaultClient.Do(req)
}

func associate() error {
	_, err := makeRequest("PUT", "https://example.com") // want `_.Body \(io.ReadCloser\) was not closed`
	if err != nil {
		return err
	}

	return nil
}

// the helper only releases the response on its error path: callers own it
// on success
func drain(res *http.Response) {
	_ = res.Body.Close()
}

func doChecked(req *http.Request) (*http.Response, error) {
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}

	if res.StatusCode != http.StatusOK {
		drain(res)

		return nil, errors.New("bad status")
	}

	return res, nil
}

func useChecked(req *http.Request) error {
	_, err := doChecked(req) // want `_.Body \(io.ReadCloser\) was not closed`

	return err
}

// review #0: an error logged through a variadic ...any isn't an assertion
type logger struct{}

func (logger) Error(args ...any) {}

func loggedError(log logger) {
	f, err := os.Open("logged") // want `f \(\*os.File\) was not closed`
	log.Error(err)
	_ = f.Name()
}

// review #1: reassigning the variable loses the first closer
func reassigned() {
	f, _ := os.Open("first") // want `f \(\*os.File\) was not closed`
	f, _ = os.Open("second")
	defer f.Close()
}

// review #2/#7: a connection accepted from a listener must be closed
func accepted() {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()

	c, _ := ln.Accept() // want `c \(net.Conn\) was not closed`
	_ = c.RemoteAddr()
}

// a closure that doesn't escape doesn't own what it captures
func localClosure() {
	f, _ := os.Open("l") // want `f \(\*os.File\) was not closed`
	name := func() string { return f.Name() }
	_ = name()
}

// a gzip writer must be closed to flush its data
func gzipWriter(w io.Writer) {
	gz := gzip.NewWriter(w) // want `gz \(\*compress/gzip.Writer\) was not closed`
	_, _ = gz.Write([]byte("data"))
}

// removing a temporary file doesn't close it (seen in the wild)
func tempFile(src io.Reader) error {
	tmpFile, err := os.CreateTemp("", "") // want `tmpFile \(\*os.File\) was not closed`
	if err != nil {
		return err
	}

	defer func() {
		_ = os.Remove(tmpFile.Name())
	}()

	_, err = io.Copy(tmpFile, src)

	return err
}

// asserting that the error is nil means the closer is live
type assertions struct{}

func (assertions) Equal(want, got any) {}

func errorIsNil(c assertions) {
	_, err := os.Open("present") // want `_ \(\*os.File\) was not closed`
	c.Equal(nil, err)
}

func main() {}
