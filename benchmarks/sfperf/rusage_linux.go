//go:build linux

package main

import "syscall"

// peakRSS returns the peak resident set size of this process and of its largest waited-for
// child (the engine runs as a child process), in bytes.
func peakRSS() (self, children int64) {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		self = ru.Maxrss * 1024
	}
	if syscall.Getrusage(syscall.RUSAGE_CHILDREN, &ru) == nil {
		children = ru.Maxrss * 1024
	}
	return self, children
}
