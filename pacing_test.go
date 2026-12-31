package main

import (
	"context"
	"io"
	"sync"
	"time"
)

type linkProbe struct {
	sync.Mutex
	next time.Time
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type pacedBody struct {
	io.ReadCloser
	ctx context.Context
	p   *linkProbe
	end time.Time
}

func (b *pacedBody) Read(buf []byte) (int, error) {
	if !time.Now().Before(b.end) {
		return b.ReadCloser.Read(buf)
	}
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := b.ReadCloser.Read(buf[:min(len(buf), 32<<10)])
	if n == 0 {
		return n, err
	}
	b.p.Lock()
	now := time.Now()
	if b.p.next.Before(now) {
		b.p.next = now
	}
	until := minTime(b.end, b.p.next.Add(time.Duration(n)*8*time.Second/2100000))
	b.p.next = until
	b.p.Unlock()
	select {
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	case <-time.After(time.Until(until)):
		return n, err
	}
}
