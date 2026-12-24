//go:build linux

package main

import (
	"bufio"
	"bytes"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// memSample is one reading of resident memory: this process (service + harness) and its
// child processes (the sf-engine calls), in bytes.
type memSample struct {
	at       time.Time
	self     int64
	children int64
}

// memSampler reads the resident set size of this process and of its children at a fixed
// interval, so a run can report its peak memory per phase (SF-NFR-01) and not only the
// process-lifetime maximum.
type memSampler struct {
	mu      sync.Mutex
	samples []memSample
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
}

func startMemSampler(every time.Duration) *memSampler {
	m := &memSampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(m.done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			m.take()
			select {
			case <-m.stop:
				m.take()
				return
			case <-t.C:
			}
		}
	}()
	return m
}

func (m *memSampler) take() {
	self := rssOf("self")
	var children int64
	pid := strconv.Itoa(os.Getpid())
	if ents, err := os.ReadDir("/proc"); err == nil {
		for _, e := range ents {
			if e.Name()[0] < '0' || e.Name()[0] > '9' {
				continue
			}
			// A child that has not exec'd yet (fork/vfork) still reports this process' memory.
			if ppidOf(e.Name()) == pid && commOf(e.Name()) != selfComm {
				children += rssOf(e.Name())
			}
		}
	}
	m.mu.Lock()
	m.samples = append(m.samples, memSample{at: time.Now(), self: self, children: children})
	m.mu.Unlock()
}

// Stop ends sampling; later calls do nothing.
func (m *memSampler) Stop() {
	m.once.Do(func() {
		close(m.stop)
		<-m.done
	})
}

// peakBetween returns the peak resident memory of this process, of its children and of both
// together over the samples taken in [from, to).
func (m *memSampler) peakBetween(from, to time.Time) (self, children, combined int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.samples {
		if s.at.Before(from) || !s.at.Before(to) {
			continue
		}
		self, children, combined = max(self, s.self), max(children, s.children), max(combined, s.self+s.children)
	}
	return self, children, combined
}

func rssOf(pid string) int64 {
	f, err := os.Open("/proc/" + pid + "/status")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := bytes.CutPrefix(sc.Bytes(), []byte("VmRSS:")); ok {
			fs := strings.Fields(string(v))
			if len(fs) > 0 {
				kb, _ := strconv.ParseInt(fs[0], 10, 64)
				return kb * 1024
			}
		}
	}
	return 0
}

var selfComm = commOf("self")

func commOf(pid string) string {
	b, _ := os.ReadFile("/proc/" + pid + "/comm")
	return strings.TrimSpace(string(b))
}

func ppidOf(pid string) string {
	b, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return ""
	}
	// pid (comm) state ppid ...: comm may hold spaces, so split after the last ')'.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return ""
	}
	fs := strings.Fields(string(b[i+1:]))
	if len(fs) < 2 {
		return ""
	}
	return fs[1]
}
