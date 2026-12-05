package interfaces

import "time"

// Clock provides the current time for an instance, allowing deterministic
// testing without process-global clock mutation.
type Clock interface {
	Now() time.Time
}

// ClockFunc adapts a function to a Clock.
type ClockFunc func() time.Time

// Now calls f().
func (f ClockFunc) Now() time.Time { return f() }

// SystemClock returns the real wall clock backed by time.Now.
func SystemClock() Clock { return ClockFunc(time.Now) }
