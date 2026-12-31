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
