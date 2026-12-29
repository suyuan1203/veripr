package case05

import "sync"

type Counter struct {
	mu     sync.Mutex
	counts map[string]int
}

func NewCounter() *Counter {
	return &Counter{counts: make(map[string]int)}
}

func (c *Counter) Record(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[key]++
}

func RecordBatch(c *Counter, keys []string) {
	var wg sync.WaitGroup
	for _, k := range keys {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			c.Record(key)
		}(k)
	}
	wg.Wait()
}
