package startup

import (
	"sync"
	"testing"
)

func TestCache(t *testing.T) {
	c := NewCache()
	if _, ok := c.Get("s1"); ok {
		t.Fatal("empty cache must miss")
	}
	c.Set("s1", Progress{PhaseGenWorld, 42})
	if p, ok := c.Get("s1"); !ok || p.Phase != PhaseGenWorld || p.Percent != 42 {
		t.Fatalf("Get = {%v,%v}", p, ok)
	}
	c.Clear("s1")
	if _, ok := c.Get("s1"); ok {
		t.Fatal("Clear must remove")
	}
}

func TestCacheConcurrent(t *testing.T) {
	c := NewCache()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); c.Set("s1", Progress{PhaseLoadingMods, 0}) }()
		go func() { defer wg.Done(); c.Get("s1") }()
	}
	wg.Wait()
}
