package startup

import "sync"

// Cache holds the latest boot Progress per server id. Ephemeral (process-local);
// progress need not survive a control-plane restart.
type Cache struct {
	mu sync.Mutex
	m  map[string]Progress
}

func NewCache() *Cache { return &Cache{m: map[string]Progress{}} }

func (c *Cache) Set(id string, p Progress) {
	c.mu.Lock()
	c.m[id] = p
	c.mu.Unlock()
}

func (c *Cache) Get(id string) (Progress, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.m[id]
	return p, ok
}

func (c *Cache) Clear(id string) {
	c.mu.Lock()
	delete(c.m, id)
	c.mu.Unlock()
}
