// Package main is checked with -check-paths: closers that are closed, but
// not on every path that returns.
package main

import (
	"compress/gzip"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"testing"
)

var errBadStatus = errors.New("bad status")

// returns before reaching the deferred Close (the classic leak)
func statusBeforeDefer(url string) error {
	res, err := http.Get(url) // want `res.Body \(io.ReadCloser\) is not closed on the path that returns at line 24`
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return errBadStatus
	}
	defer res.Body.Close()

	return nil
}

// a second error check before the Close: the closer isn't nil there
func secondErrorBeforeClose(path string) ([]byte, error) {
	f, err := os.Open(path) // want `f \(\*os.File\) is not closed on the path that returns at line 40`
	if err != nil {
		return nil, err
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}

	f.Close()

	return data, nil
}

// closed on one branch only, falling off the end on the other
func oneBranch(path string, keep bool) {
	f, err := os.Open(path) // want `f \(\*os.File\) is not closed on the path that returns at line 58`
	if err != nil {
		return
	}

	if !keep {
		f.Close()
	}
}

// retries without closing the response it gives up on (seen in the wild)
func retryWithoutClose(req *http.Request) (*http.Response, error) {
	for i := 0; i < 3; i++ {
		res, err := http.DefaultClient.Do(req) // want `res.Body \(io.ReadCloser\) is not closed before the next iteration of the loop`
		if err != nil {
			continue
		}

		if res.StatusCode >= 500 {
			continue
		}

		return res, nil
	}

	return nil, errBadStatus
}

// review #5: declared with var
func varDeclared(url string) error {
	var res, err = http.Get(url) // want `res.Body \(io.ReadCloser\) is not closed on the path that returns at line \d+`
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return errBadStatus
	}
	defer res.Body.Close()

	return nil
}

// replaced on one branch before being closed
func replacedOnOneBranch(fallback bool) {
	f, err := os.Open("a") // want `f \(\*os.File\) is not closed before it's reassigned at line \d+`
	if err != nil {
		return
	}

	if fallback {
		f, err = os.Open("b")
		if err != nil {
			return
		}
	}
	defer f.Close()
}

// --- none of these should be reported ---

// a writer whose Close only flushes, abandoned on an error path
func compress(w io.Writer, data []byte) error {
	gz := gzip.NewWriter(w)
	if _, err := gz.Write(data); err != nil {
		return err
	}

	return gz.Close()
}

// the usual pattern
func usual(url string) error {
	res, err := http.Get(url)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return errBadStatus
	}

	return nil
}

// the error check is written the other way around
func errEqualNil(path string) {
	if f, err := os.Open(path); err == nil {
		defer f.Close()
	}
}

// errors.Is is only true when err isn't nil, so the closer is nil
func errorsIs(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}

	return f.Close()
}

// isConflict is only true when err isn't nil
func isConflict(err error) bool {
	return err != nil && err.Error() == "conflict"
}

// isLocked is only true when err isn't nil, through another helper
func isLocked(err error) bool {
	return isConflict(err) || errors.Is(err, os.ErrPermission)
}

// shouldGiveUp is true when err is nil too
func shouldGiveUp(err error) bool {
	return err == nil || err.Error() == "fatal"
}

// a helper of this package that is only true for a non-nil error guards like
// err != nil does
func errGuardHelper(path string) error {
	f, err := os.Open(path)
	if isConflict(err) {
		return nil
	}
	if isLocked(err) {
		return nil
	}
	if err != nil {
		return err
	}

	return f.Close()
}

// a helper that is also true for a nil error doesn't guard anything
func notAnErrGuardHelper(path string) error {
	f, err := os.Open(path) // want `f \(\*os.File\) is not closed on the path that returns at line 191`
	if shouldGiveUp(err) {
		return nil
	}
	if err != nil {
		return err
	}

	return f.Close()
}

// the closer is nil-checked
func nilChecked(path string) {
	f, _ := os.Open(path)
	if f == nil {
		return
	}
	defer f.Close()
}

// the error is checked together with another condition
func combinedCheck(path string, strict bool) error {
	f, err := os.Open(path)
	if err != nil && strict {
		return err
	}
	if err != nil {
		return nil
	}
	defer f.Close()

	return nil
}

// paths that end in a panic, os.Exit or t.Fatal don't return
func noReturn(t *testing.T, path string) {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}

	info, err := f.Stat()
	if err != nil {
		log.Fatal(err)
	}
	if info.Size() == 0 {
		panic("empty")
	}

	f.Close()
}

// returned on one path, closed on the other
func returnedOrClosed(path string, keep bool) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	if keep {
		return f, nil
	}

	return nil, f.Close()
}

// closed in a loop, per iteration
func loop(paths []string) {
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}

		f.Close()
	}
}

// released by a cleanup closure written before it's obtained
func cleanupClosure(path string) error {
	var f *os.File

	defer func() {
		if f != nil {
			f.Close()
		}
	}()

	var err error

	f, err = os.Open(path)
	if err != nil {
		return err
	}

	_, err = f.Stat()

	return err
}

// obtained inside a closure, released by the enclosing function
func retry(fn func() error) error { return fn() }

func obtainedInClosure(url string) error {
	var res *http.Response

	err := retry(func() error {
		var err error
		res, err = http.Get(url)

		return err
	})
	if err != nil {
		return err
	}
	defer res.Body.Close()

	return nil
}

func main() {}
