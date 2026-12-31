package gdrive

import (
	"testing"
	"time"
)

// SetRetryDelays shortens the waits of a test.
func SetRetryDelays(t *testing.T, delays ...time.Duration) {
	before := retryDelays
	retryDelays = delays
	t.Cleanup(func() { retryDelays = before })
}

// Remembered tells how many locations are known once one is opened at each of
// these times.
func Remembered(times ...time.Time) int {
	var m memos
	for i, at := range times {
		m.of("u", string(rune('a'+i)), at)
	}

	return len(m.all)
}
