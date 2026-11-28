//go:build ignore

// Command sleeper does nothing for ten minutes. The tests of the loop package
// start it with `go run` (see loop_test.go); the build tag keeps it out of the
// package.
package main

import "time"

func main() { time.Sleep(10 * time.Minute) }
