// Package shake holds test fixtures for varying the timing between
// goroutines. It lives under testdata, so `go test ./...` skips it.
package shake

import "sync"

// Cache computes each value once. Or means to: GetOrCompute checks for the
// value and stores it under the lock, but computes it outside, so two callers
// that arrive together both compute it. A check-then-act bug like this needs
// one goroutine to stop between the check and the store, which it rarely does.
type Cache struct {
	mu sync.Mutex
	m  map[string]int
}

func NewCache() *Cache { return &Cache{m: map[string]int{}} }

func (c *Cache) GetOrCompute(key string, compute func() int) int {
	c.mu.Lock()
	v, ok := c.m[key]
	c.mu.Unlock()
	if ok {
		return v
	}
	v = compute()
	c.mu.Lock()
	c.m[key] = v
	c.mu.Unlock()
	return v
}
