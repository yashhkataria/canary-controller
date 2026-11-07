package lock_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yashhkataria/canary-controller/internal/lock"
)

func TestOnlyOneAcquireWins(t *testing.T) {
	rdb := newRedis(t)
	key := lock.Key(t.Name())

	var mu sync.Mutex
	var winners []string
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			l, err := lock.New(rdb, "replica-"+string(rune('a'+i)), 5*time.Second).Acquire(context.Background(), key)
			if err != nil {
				t.Errorf("acquire: %v", err)
				return
			}
			if l != nil {
				mu.Lock()
				winners = append(winners, l.Value())
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("%d replicas acquired the same lock, want exactly 1: %v", len(winners), winners)
	}
}

func TestValueIsReplicaAndToken(t *testing.T) {
	rdb := newRedis(t)
	c := lock.New(rdb, "controller-0", 5*time.Second)
	a, _ := c.Acquire(context.Background(), lock.Key(t.Name()+"-a"))
	b, _ := c.Acquire(context.Background(), lock.Key(t.Name()+"-b"))
	if a == nil || b == nil {
		t.Fatal("acquire failed")
	}
	if !strings.HasPrefix(a.Value(), "controller-0:") || len(a.Value()) != len("controller-0:")+32 {
		t.Errorf("value = %q, want controller-0:<32 hex chars>", a.Value())
	}
	if a.Value() == b.Value() {
		t.Error("two locks from the same replica share a token")
	}
	if got, _ := c.Holder(context.Background(), a.Key()); got != a.Value() {
		t.Errorf("holder = %q, want %q", got, a.Value())
	}
}

func TestLockExpires(t *testing.T) {
	rdb := newRedis(t)
	key := lock.Key(t.Name())
	first, err := lock.New(rdb, "a", 300*time.Millisecond).Acquire(context.Background(), key)
	if err != nil || first == nil {
		t.Fatalf("first acquire: %v %v", first, err)
	}
	if l, _ := lock.New(rdb, "b", time.Second).Acquire(context.Background(), key); l != nil {
		t.Fatal("acquired a lock that is still held")
	}
	time.Sleep(500 * time.Millisecond)
	if l, _ := lock.New(rdb, "b", time.Second).Acquire(context.Background(), key); l == nil {
		t.Fatal("could not acquire after the TTL passed")
	}
}

func TestRenewOnlyOwnLock(t *testing.T) {
	ctx := context.Background()
	rdb := newRedis(t)
	key := lock.Key(t.Name())
	a := lock.New(rdb, "a", 400*time.Millisecond)

	l, _ := a.Acquire(ctx, key)
	if l == nil {
		t.Fatal("acquire failed")
	}
	for i := 0; i < 4; i++ {
		time.Sleep(200 * time.Millisecond)
		if ok, err := l.Renew(ctx); !ok || err != nil {
			t.Fatalf("renew %d of own live lock = %v, %v", i, ok, err)
		}
	}
	if pttl := rdb.PTTL(ctx, key).Val(); pttl < 200*time.Millisecond {
		t.Errorf("TTL after renew = %s, want close to 400ms", pttl)
	}

	if err := rdb.Set(ctx, key, "b:someone-else", time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, _ := l.Renew(ctx); ok {
		t.Error("renewed a lock now held by someone else")
	}
	if got := rdb.Get(ctx, key).Val(); got != "b:someone-else" {
		t.Errorf("renew changed someone else's lock: %q", got)
	}

	rdb.Del(ctx, key)
	if ok, _ := l.Renew(ctx); ok {
		t.Error("renewed a lock that no longer exists")
	}
}

func TestReleaseOnlyOwnLock(t *testing.T) {
	ctx := context.Background()
	rdb := newRedis(t)
	key := lock.Key(t.Name())

	l, _ := lock.New(rdb, "a", 5*time.Second).Acquire(ctx, key)
	if err := rdb.Set(ctx, key, "b:took-over", 5*time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, _ := l.Release(ctx); ok {
		t.Error("released someone else's lock")
	}
	if got := rdb.Get(ctx, key).Val(); got != "b:took-over" {
		t.Errorf("release deleted someone else's lock: %q", got)
	}

	rdb.Del(ctx, key)
	l, _ = lock.New(rdb, "a", 5*time.Second).Acquire(ctx, key)
	if ok, err := l.Release(ctx); !ok || err != nil {
		t.Fatalf("release own lock = %v, %v", ok, err)
	}
	if n := rdb.Exists(ctx, key).Val(); n != 0 {
		t.Error("lock still exists after release")
	}
}

func TestRedisDownIsAnError(t *testing.T) {
	rdb := newRedis(t)
	c := lock.New(rdb, "a", time.Second)
	l, _ := c.Acquire(context.Background(), lock.Key(t.Name()))
	_ = rdb.Close()
	if _, err := c.Acquire(context.Background(), lock.Key(t.Name()+"-2")); err == nil {
		t.Error("acquire on a closed client should fail")
	}
	if ok, err := l.Renew(context.Background()); ok || err == nil {
		t.Errorf("renew on a closed client = %v, %v; want false and an error", ok, err)
	}
}
