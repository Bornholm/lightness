package main

import (
	"sync"
	"time"
)

// turnTTL is how long the counts of a turn are kept after its last call. A
// turn that waits longer for its user starts its counts again.
const turnTTL = 6 * time.Hour

// budget counts the calls of each turn, per kind of call. The counts live in
// the process: a plugin started again forgets them.
type budget struct {
	mu    sync.Mutex
	now   func() time.Time
	turns map[string]*turnCount
}

type turnCount struct {
	calls map[string]int
	last  time.Time
}

func newBudget() *budget {
	return &budget{now: time.Now, turns: map[string]*turnCount{}}
}

// take counts one call of kind in turn, unless the turn already made limit
// of them: then it returns false. A call outside a turn, from the terminal
// of a person, is not counted.
func (b *budget) take(turn, kind string, limit int) bool {
	if turn == "" {
		return true
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()

	for id, count := range b.turns {
		if now.Sub(count.last) > turnTTL {
			delete(b.turns, id)
		}
	}

	count, ok := b.turns[turn]
	if !ok {
		count = &turnCount{calls: map[string]int{}}
		b.turns[turn] = count
	}

	count.last = now

	if count.calls[kind] >= limit {
		return false
	}

	count.calls[kind]++

	return true
}
