//go:build integration

package httpapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestRedisRideStoreSharesOffersTransitionsAndExpiry(t *testing.T) {
	address := os.Getenv("REDIS_URL")
	if address == "" {
		t.Fatal("REDIS_URL must point to local Redis")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := NewRedisRideStore(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := first.Close(); err != nil {
			t.Errorf("cleanup failed: %v", err)
		}
	})
	second, err := NewRedisRideStore(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Errorf("cleanup failed: %v", err)
		}
	})
	id := fmt.Sprintf("phase4-%d", time.Now().UnixNano())
	driver := id + "-driver"
	t.Cleanup(func() {
		if err := first.client.Del(context.Background(), storeKey("ride", id), storeKey("offer", id), storeKey("driver-lock", driver)).Err(); err != nil {
			t.Errorf("cleanup failed: %v", err)
		}
	})
	if err := first.Create(ctx, Ride{ID: id, UserID: "synthetic", Status: "requested"}); err != nil {
		t.Fatal(err)
	}
	if err := first.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if ride, err := second.Get(ctx, id); err != nil || ride.ID != id {
		t.Fatalf("stored ride %v: %v", ride, err)
	}
	if _, err := second.Get(ctx, id+"-missing"); !errors.Is(err, errRideNotFound) {
		t.Fatal(err)
	}
	if _, err := second.Transition(ctx, id+"-missing", "matched"); !errors.Is(err, errRideNotFound) {
		t.Fatal(err)
	}
	if claimed, err := first.Offer(ctx, id, driver); err != nil || !claimed {
		t.Fatalf("first offer = %t, %v", claimed, err)
	}
	if claimed, err := second.Offer(ctx, id+"-other", driver); err != nil || claimed {
		t.Fatalf("duplicate offer = %t, %v", claimed, err)
	}
	if ttl, err := first.client.TTL(ctx, storeKey("offer", id)).Result(); err != nil || ttl <= 0 || ttl > offerTTL {
		t.Fatalf("offer TTL = %v, %v", ttl, err)
	}
	if ride, err := second.Transition(ctx, id, "matched"); err != nil || ride.Status != "matched" {
		t.Fatalf("transition = %+v, %v", ride, err)
	}
	if _, err := first.Transition(ctx, id, "cancelled"); !errors.Is(err, errRideConflict) {
		t.Fatalf("duplicate transition error = %v", err)
	}
	if err := first.client.PExpire(ctx, storeKey("driver-lock", driver), 100*time.Millisecond).Err(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if claimed, err := second.Offer(ctx, id+"-other", driver); err != nil || !claimed {
		t.Fatalf("offer after expiry = %t, %v", claimed, err)
	}
	t.Cleanup(func() {
		if err := first.client.Del(context.Background(), storeKey("offer", id+"-other")).Err(); err != nil {
			t.Errorf("cleanup failed: %v", err)
		}
	})
}
