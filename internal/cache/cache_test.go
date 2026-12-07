package cache

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestGetSetAndExpiry(t *testing.T) {
	now := time.Unix(1000, 0)
	c := New[string, int](10)
	c.now = func() time.Time { return now }

	c.Set("a", 1, time.Minute)
	if v, ok := c.Get("a"); !ok || v != 1 {
		t.Fatalf("got %v %v", v, ok)
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.Get("a"); ok {
		t.Fatal("entry should have expired")
	}
}

func TestSizeIsBounded(t *testing.T) {
	c := New[int, int](3)
	for i := 0; i < 100; i++ {
		c.Set(i, i, time.Hour)
	}
	if c.Len() > 3 {
		t.Fatalf("len = %d, want <= 3", c.Len())
	}
	if v, ok := c.Get(99); !ok || v != 99 {
		t.Fatal("newest entry should be present")
	}
}

func TestConcurrentUse(t *testing.T) {
	c := New[string, int](50)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				k := fmt.Sprint(i % 80)
				c.Set(k, i, time.Second)
				c.Get(k)
			}
		}(g)
	}
	wg.Wait()
	if c.Len() > 50 {
		t.Fatalf("len = %d", c.Len())
	}
}
