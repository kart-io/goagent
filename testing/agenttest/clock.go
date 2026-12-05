// Package agenttest provides an isolated, first-class test harness aligned
// with production execution.Scope wiring, instance-level controllable clocks,
// and structured observation assertions.
package agenttest

import (
	"sync"
	"time"

	"github.com/kart-io/goagent/interfaces"
)

// Clock is a concurrency-safe, instance-level controllable clock for
// deterministic tests. Each test owns its own Clock, so parallel tests never
// interfere with one another.
type Clock struct {
	mu     sync.RWMutex
	frozen bool
	at     time.Time
}

var _ interfaces.Clock = (*Clock)(nil)

// NewClock returns a Clock initially tracking the real system clock.
func NewClock() *Clock {
	return &Clock{}
}

// Now returns the frozen time if frozen, or time.Now otherwise.
func (c *Clock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.frozen {
		return c.at
	}
	return time.Now()
}

// Freeze stops the clock at its current time and returns c for chaining.
func (c *Clock) Freeze() *Clock {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.frozen {
		c.at = time.Now()
		c.frozen = true
	}
	return c
}

// FreezeAt stops the clock at t and returns c for chaining.
func (c *Clock) FreezeAt(t time.Time) *Clock {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = t
	c.frozen = true
	return c
}

// Travel advances the clock by d, freezing it at the resulting time.
func (c *Clock) Travel(d time.Duration) *Clock {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.frozen {
		c.at = time.Now()
		c.frozen = true
	}
	c.at = c.at.Add(d)
	return c
}

// TravelTo sets the clock to t and freezes it there.
func (c *Clock) TravelTo(t time.Time) *Clock {
	return c.FreezeAt(t)
}

// Reset resumes tracking real system time.
func (c *Clock) Reset() *Clock {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frozen = false
	c.at = time.Time{}
	return c
}
