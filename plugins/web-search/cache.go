package main

import (
	"context"
	"sync"
	"time"
)

const (
	// pageTTL is how long a turn finds a page it read again without
	// reading it again.
	pageTTL = 5 * time.Minute
	// maxCachedBytes bounds the text the cache holds, all turns together.
	maxCachedBytes = 64 << 20
	// paceInterval is the least time between two reads of one address.
	paceInterval = time.Second
)

type cacheKey struct {
	turn     string
	url      string
	maxBytes int64
}

type cachedPage struct {
	page page
	at   time.Time
	size int
}

// pageCache keeps the pages each turn read for a few minutes: reading a long
// text in parts reads the page once. A call outside a turn is not cached.
type pageCache struct {
	mu    sync.Mutex
	now   func() time.Time
	pages map[cacheKey]cachedPage
	size  int
}

func newPageCache() *pageCache {
	return &pageCache{now: time.Now, pages: map[cacheKey]cachedPage{}}
}

func (c *pageCache) get(key cacheKey) (page, bool) {
	if key.turn == "" {
		return page{}, false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.expire()

	cached, ok := c.pages[key]

	return cached.page, ok
}

func (c *pageCache) put(key cacheKey, p page) {
	if key.turn == "" {
		return
	}

	size := len(p.Content) + len(p.Title) + len(p.FinalURL)
	if size > maxCachedBytes {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.expire()

	if old, ok := c.pages[key]; ok {
		c.size -= old.size
		delete(c.pages, key)
	}

	// The oldest pages leave first, until the new one fits.
	for c.size+size > maxCachedBytes {
		var (
			oldest cacheKey
			at     time.Time
		)
		for k, v := range c.pages {
			if at.IsZero() || v.at.Before(at) {
				oldest, at = k, v.at
			}
		}

		c.size -= c.pages[oldest].size
		delete(c.pages, oldest)
	}

	c.pages[key] = cachedPage{page: p, at: c.now(), size: size}
	c.size += size
}

func (c *pageCache) expire() {
	now := c.now()

	for k, v := range c.pages {
		if now.Sub(v.at) > pageTTL {
			c.size -= v.size
			delete(c.pages, k)
		}
	}
}

// pace keeps the reads of one address at least paceInterval apart, all
// callers together.
type pace struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func newPace() *pace {
	return &pace{last: map[string]time.Time{}}
}

// wait returns once the address may be read, or when ctx ends.
func (p *pace) wait(ctx context.Context, address string) error {
	p.mu.Lock()

	now := time.Now()

	for k, at := range p.last {
		if now.Sub(at) > paceInterval {
			delete(p.last, k)
		}
	}

	next := now
	if at, ok := p.last[address]; ok {
		next = at.Add(paceInterval)
	}

	previous, had := p.last[address]
	p.last[address] = next
	p.mu.Unlock()

	delay := time.Until(next)
	if delay <= 0 {
		return nil
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		// The slot goes back, unless a later caller took the next one.
		p.mu.Lock()
		if p.last[address].Equal(next) {
			if had {
				p.last[address] = previous
			} else {
				delete(p.last, address)
			}
		}
		p.mu.Unlock()

		return context.Cause(ctx)
	}
}
