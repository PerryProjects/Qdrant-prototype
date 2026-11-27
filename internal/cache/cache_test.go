package cache_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/cache"
)

func TestExpiryAndEviction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := cache.New[int](2, time.Minute)
		c.Set("a", 1)
		c.Set("b", 2)
		if v, ok := c.Get("a"); !ok || v != 1 {
			t.Fatal("a must be cached")
		}
		c.Set("c", 3) // evicts b (least recently used), not a
		if _, ok := c.Get("b"); ok {
			t.Fatal("b must have been evicted")
		}
		if _, ok := c.Get("a"); !ok {
			t.Fatal("a was recently used and must stay")
		}
		time.Sleep(time.Minute) // fake clock inside the synctest bubble
		if _, ok := c.Get("a"); ok {
			t.Fatal("a must have expired")
		}
	})
}

func TestGetOrLoadCoalescesAndDoesNotCacheErrors(t *testing.T) {
	c := cache.New[string](8, time.Minute)
	var loads atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			v, err := c.GetOrLoad(context.Background(), "q", func(context.Context) (string, error) {
				loads.Add(1)
				<-release
				return "vec", nil
			})
			if err != nil || v != "vec" {
				t.Errorf("got %q, %v", v, err)
			}
		})
	}
	time.Sleep(50 * time.Millisecond) // let all callers pile up behind the single flight
	close(release)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("loader ran %d times for 20 concurrent callers, want 1", n)
	}
	// a cached value is served without loading
	if _, err := c.GetOrLoad(context.Background(), "q", func(context.Context) (string, error) { return "", errors.New("must not run") }); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("boom")
	calls := 0
	for range 2 {
		_, err := c.GetOrLoad(context.Background(), "bad", func(context.Context) (string, error) { calls++; return "", boom })
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	}
	if calls != 2 {
		t.Fatalf("errors must not be cached; loader ran %d times", calls)
	}
}

func TestLoaderSurvivesCancelledFirstCaller(t *testing.T) {
	c := cache.New[int](4, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	v, err := c.GetOrLoad(ctx, "k", func(ctx context.Context) (int, error) {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 7, nil
	})
	if err != nil || v != 7 {
		t.Fatalf("a cancelled caller must not poison the load: %v %v", v, err)
	}
}
