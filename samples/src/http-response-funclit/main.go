package main

import "net/http"

func main() {
	res, _ := http.Get("https://www.google.com")

	defer func() {
		res.Body.Close()
	}()

	res2, _ := http.Get("https://www.google.com") // want `res2.Body \(io.ReadCloser\) was not closed`

	defer func() {
		_ = res2
	}()

	res3, _ := http.Get("https://www.google.com")

	func() {
		res3.Body.Close()
	}()

	res4, _ := http.Get("https://www.google.com") // want `res4.Body \(io.ReadCloser\) was not closed`

	func() {
		_ = res4
	}()
}
