//go:build !linux

package main

// peakRSS is measured on Linux only (the benchmark containers); elsewhere it reports zero.
func peakRSS() (self, children int64) { return 0, 0 }
