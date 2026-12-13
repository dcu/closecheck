// Package main closes its closers in nested blocks, closures and aliases;
// none of these should be reported.
package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
)

// closed in an else branch
func elseBranch() error {
	f, err := os.Open("x")
	if err != nil {
		return err
	} else {
		defer f.Close()
	}

	return nil
}

// closed inside a loop, per iteration
func loop(urls []string) {
	for _, u := range urls {
		res, err := http.Get(u)
		if err != nil {
			continue
		}

		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
	}
}

// closed in a switch case and a select case
func switchSelect(kind int, done chan struct{}) {
	f, _ := os.Open("s")

	switch kind {
	case 1:
		f.Close()
	default:
		_ = f.Close()
	}

	g, _ := os.Open("g")

	select {
	case <-done:
		g.Close()
	}
}

// opened inside a closure, assigned to an outer variable and closed outside
func retryPattern() error {
	var res *http.Response

	err := retry(func() error {
		var err error
		res, err = http.Get("https://example.com")

		return err
	})
	if err != nil {
		return err
	}

	defer res.Body.Close()

	return nil
}

func retry(fn func() error) error {
	return fn()
}

// closed through an alias of the closer or of the struct holding it
func aliases() {
	res, _ := http.Get("https://example.com")
	body := res.Body
	defer body.Close()

	res2, _ := http.Get("https://example.com")
	r := res2
	r.Body.Close()

	var f io.Closer
	g, _ := os.Open("g")
	f = g
	f.Close()
}

// closed with CloseWithError
func pipes() {
	_, w := io.Pipe()
	_ = w.CloseWithError(errors.New("boom"))
}

// closed through a method value
func methodValue() {
	f, _ := os.Open("m")
	defer must(f.Close)
}

func must(fn func() error) {
	if err := fn(); err != nil {
		panic(err)
	}
}

// closed in a cleanup function
func TestCleanup(t *testing.T) {
	f, err := os.Open("c")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { f.Close() })
}

// opened and closed inside a function literal
func TestSubtest(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		res, err := http.Get("https://example.com")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
	})
}

// closed in an if statement initializer
func ifInit() {
	if f, err := os.Open("i"); err == nil {
		defer f.Close()
	}
}

// a type assertion of the closer is closed
func typeAssert() {
	var c interface{}
	f, _ := os.Open("t")
	c = f
	c.(io.Closer).Close()
}

// shadowed variables are tracked by identity, not by name
func shadow() {
	f, _ := os.Open("outer")
	defer f.Close()

	{
		f, _ := os.Open("inner")
		f.Close()
	}
}

// assigned on either branch and closed after both
func eitherBranch(primary bool) {
	var f *os.File
	var err error

	if primary {
		f, err = os.Open("primary")
	} else {
		f, err = os.Open("secondary")
	}
	if err != nil {
		return
	}
	defer f.Close()
}

// the old value is handed to the call that replaces it
func reopen(f *os.File) (*os.File, error) {
	_ = f.Close()

	return os.Open(f.Name())
}

func reopened() {
	f, err := os.Open("r")
	if err != nil {
		return
	}

	f, err = reopen(f)
	if err != nil {
		return
	}
	defer f.Close()
}

// closed on every iteration before being replaced
func retryLoop(url string) {
	var res *http.Response
	var err error

	for i := 0; i < 3; i++ {
		res, err = http.Get(url)
		if err == nil && res.StatusCode == http.StatusOK {
			break
		}
		if err == nil {
			res.Body.Close()
		}
	}
	if err != nil {
		return
	}
	defer res.Body.Close()
}

func main() {}
