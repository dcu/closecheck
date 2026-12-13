package main

import "os"

func must(f func() error) {
	if err := f(); err != nil {
		panic(err)
	}
}

func main() {
	f, _ := os.Open("")
	must(f.Close)
}
