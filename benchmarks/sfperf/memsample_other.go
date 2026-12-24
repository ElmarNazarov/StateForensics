//go:build !linux

package main

import "time"

type memSampler struct{}

func startMemSampler(time.Duration) *memSampler { return &memSampler{} }

func (m *memSampler) Stop() {}

func (m *memSampler) peakBetween(_, _ time.Time) (self, children, combined int64) { return 0, 0, 0 }
