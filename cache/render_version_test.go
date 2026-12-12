package cache

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestSubscriptionRenderVersionMonotonicAndConcurrent(t *testing.T) {
	start := GetSubscriptionRenderVersion()

	const goroutines = 16
	const perGoroutine = 200
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				v := BumpSubscriptionRenderVersion()
				if v <= start {
					t.Errorf("bumped version %d <= start %d", v, start)
				}
				_ = GetSubscriptionRenderVersion()
			}
		}()
	}
	wg.Wait()

	want := start + goroutines*perGoroutine
	if got := GetSubscriptionRenderVersion(); got != want {
		t.Fatalf("GetSubscriptionRenderVersion() = %d, want %d", got, want)
	}
}

func TestTemplateContentInvalidationBumpsRenderVersion(t *testing.T) {
	v0 := GetSubscriptionRenderVersion()
	SetTemplateContent("demo.yaml", "port: 7890")
	if v1 := GetSubscriptionRenderVersion(); v1 != v0 {
		t.Fatalf("SetTemplateContent should not bump version: got %d, want %d", v1, v0)
	}

	InvalidateTemplateContent("demo.yaml")
	v2 := GetSubscriptionRenderVersion()
	if v2 <= v0 {
		t.Fatalf("InvalidateTemplateContent should bump version: before=%d after=%d", v0, v2)
	}

	InvalidateAllTemplateContent()
	v3 := GetSubscriptionRenderVersion()
	if v3 <= v2 {
		t.Fatalf("InvalidateAllTemplateContent should bump version: before=%d after=%d", v2, v3)
	}
}

func TestMapCacheOnMutateCallback(t *testing.T) {
	type item struct {
		ID   int
		Name string
	}
	c := NewMapCache(func(v item) int { return v.ID })
	var calls atomic.Int32
	c.SetOnMutate(func() {
		// Verify callback runs after lock release (re-entrant read must not deadlock)
		_ = c.Count()
		calls.Add(1)
	})

	c.LoadAll([]item{{ID: 1, Name: "a"}})
	if calls.Load() != 0 {
		t.Fatalf("LoadAll should not trigger onMutate, got %d", calls.Load())
	}

	c.Set(2, item{ID: 2, Name: "b"})
	if calls.Load() != 1 {
		t.Fatalf("Set should trigger onMutate once, got %d", calls.Load())
	}

	c.Delete(999)
	if calls.Load() != 1 {
		t.Fatalf("Delete of missing key should not trigger onMutate, got %d", calls.Load())
	}

	c.Delete(2)
	if calls.Load() != 2 {
		t.Fatalf("Delete of existing key should trigger onMutate, got %d", calls.Load())
	}

	c.Clear()
	if calls.Load() != 3 {
		t.Fatalf("Clear should trigger onMutate, got %d", calls.Load())
	}
}
