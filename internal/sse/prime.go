package sse

import (
	"net/http"
	"sync"
	"time"
)

const primeRepeatInterval = time.Second

type PrimeWriter struct {
	inner    http.ResponseWriter
	flusher  http.Flusher
	hdr      http.Header
	initial  http.Header
	frame    []byte
	delay    time.Duration
	interval time.Duration

	mu      sync.Mutex
	wrote   bool
	primed  bool
	synced  bool
	stopped bool
	started bool

	stop chan struct{}
	done chan struct{}
}

func NewPrimeWriter(w http.ResponseWriter, frame []byte, delay, interval time.Duration) *PrimeWriter {
	if w == nil || len(frame) == 0 || delay <= 0 {
		return nil
	}
	flusher, _ := w.(http.Flusher)
	initial := make(http.Header, len(w.Header()))
	for k, vs := range w.Header() {
		cp := make([]string, len(vs))
		copy(cp, vs)
		initial[k] = cp
	}
	hdr := make(http.Header, len(initial))
	for k, vs := range initial {
		cp := make([]string, len(vs))
		copy(cp, vs)
		hdr[k] = cp
	}
	return &PrimeWriter{
		inner:    w,
		flusher:  flusher,
		hdr:      hdr,
		initial:  initial,
		frame:    frame,
		delay:    delay,
		interval: interval,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
}

func (p *PrimeWriter) Start() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started || p.stopped {
		return
	}
	p.started = true
	go p.loop()
}

func (p *PrimeWriter) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.stopped = true
	started := p.started
	p.mu.Unlock()
	if !started {
		return
	}
	close(p.stop)
	<-p.done
}

func (p *PrimeWriter) Primed() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.primed
}

func (p *PrimeWriter) Header() http.Header {
	p.mu.Lock()
	primed := p.primed
	p.mu.Unlock()
	if primed {
		return p.inner.Header()
	}
	return p.hdr
}

func (p *PrimeWriter) WriteHeader(code int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.wrote = true
	if p.primed {
		return
	}
	p.syncHeadersOnce()
	p.inner.WriteHeader(code)
}

func (p *PrimeWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.wrote = true
	if p.primed {
		return p.inner.Write(b)
	}
	p.syncHeadersOnce()
	return p.inner.Write(b)
}

func (p *PrimeWriter) syncHeadersOnce() {
	if p.synced {
		return
	}
	p.synced = true
	p.syncHeaders()
}

func (p *PrimeWriter) Flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.wrote && !p.primed {
		return
	}
	if p.flusher != nil {
		p.flusher.Flush()
	}
}

func (p *PrimeWriter) Pinging() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started && !p.stopped && !p.wrote && p.interval > 0
}

func (p *PrimeWriter) Unwrap() http.ResponseWriter { return p.inner }

func (p *PrimeWriter) loop() {
	defer close(p.done)

	timer := time.NewTimer(p.delay)
	defer timer.Stop()
	select {
	case <-p.stop:
		return
	case <-timer.C:
	}
	if !p.prime() {
		return
	}
	if p.interval <= 0 {
		return
	}
	tick := time.NewTicker(min(p.interval, primeRepeatInterval))
	defer tick.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-tick.C:
			if !p.emit() {
				return
			}
		}
	}
}

func (p *PrimeWriter) prime() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped || p.wrote || p.primed {
		return false
	}
	h := p.inner.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Del("Content-Length")
	p.inner.WriteHeader(http.StatusOK)
	if _, err := p.inner.Write(p.frame); err != nil {
		p.stopped = true
		return false
	}
	if p.flusher != nil {
		p.flusher.Flush()
	}
	p.primed = true
	return true
}

func (p *PrimeWriter) emit() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped || p.wrote {
		return false
	}
	if _, err := p.inner.Write(p.frame); err != nil {
		p.stopped = true
		return false
	}
	if p.flusher != nil {
		p.flusher.Flush()
	}
	return true
}

func (p *PrimeWriter) syncHeaders() {
	inner := p.inner.Header()
	for k := range p.initial {
		if _, ok := p.hdr[k]; !ok {
			delete(inner, k)
		}
	}
	for k, vs := range p.hdr {
		cp := make([]string, len(vs))
		copy(cp, vs)
		inner[k] = cp
	}
}
