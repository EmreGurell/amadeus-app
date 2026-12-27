package boundedmap

import (
	"sync"
	"testing"
)

func TestOldestIsDropped(t *testing.T) {
	m := New[string, int](3)
	for i, k := range []string{"a", "b", "c"} {
		m.Put(k, i)
	}
	m.Put("b", 10) // an update keeps its place and the size
	m.Put("d", 3)
	if _, ok := m.Get("a"); ok {
		t.Fatal("the oldest entry was kept")
	}
	for k, want := range map[string]int{"b": 10, "c": 2, "d": 3} {
		if got, ok := m.Get(k); !ok || got != want {
			t.Fatalf("%s = %d %v, want %d", k, got, ok, want)
		}
	}
	if m.Len() != 3 {
		t.Fatalf("len %d", m.Len())
	}
	m.Put("e", 4)
	if _, ok := m.Get("b"); ok {
		t.Fatal("b, now the oldest, was kept")
	}
}

func TestPutIfAbsentKeepsTheFirst(t *testing.T) {
	m := New[string, int](2)
	if got := m.PutIfAbsent("a", 1); got != 1 {
		t.Fatalf("first = %d", got)
	}
	if got := m.PutIfAbsent("a", 2); got != 1 {
		t.Fatalf("second = %d, want the first", got)
	}
	m.Delete("a")
	if _, ok := m.Get("a"); ok || m.Len() != 0 {
		t.Fatal("deleted entry kept")
	}
	m.Put("b", 1)
	m.Put("c", 1)
	m.Put("d", 1)
	if m.Len() != 2 {
		t.Fatalf("len %d after delete and refill", m.Len())
	}
}

func TestConcurrent(t *testing.T) {
	m := New[int, int](16)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 1000 {
				m.Put(g*1000+i, i)
				m.Get(i)
				m.PutIfAbsent(i%20, g)
			}
		}()
	}
	wg.Wait()
	if m.Len() > 16 {
		t.Fatalf("len %d over the bound", m.Len())
	}
}
