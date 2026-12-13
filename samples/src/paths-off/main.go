// Package main returns early before closing; without -check-paths, which is
// off by default, that isn't reported.
package main

import (
	"errors"
	"net/http"
)

func statusBeforeDefer(url string) error {
	res, err := http.Get(url)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return errors.New("bad status")
	}
	defer res.Body.Close()

	return nil
}

func main() {}
