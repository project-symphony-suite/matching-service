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
	if err := first.Create(ctx, Ride{ID: id, UserID: "synthetic", Status: "requested", DriverID: driver}); err != nil {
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
	if _, err := second.Transition(ctx, id+"-missing", "matched", driver); !errors.Is(err, errRideNotFound) {
		t.Fatal(err)
	}
	other := Ride{ID: id + "-other", Status: "requested", DriverID: driver}
	if err := second.Create(ctx, other); !errors.Is(err, errDriverBusy) {
		t.Fatal(err)
	}
	if _, err := first.Get(ctx, other.ID); !errors.Is(err, errRideNotFound) {
		t.Fatal("busy driver created ride")
	}
	if ttl, err := first.client.TTL(ctx, storeKey("offer", id)).Result(); err != nil || ttl <= 0 || ttl > offerTTL {
		t.Fatalf("offer TTL = %v, %v", ttl, err)
	}
	for _, caller := range []actor{{"synthetic", "guest"}, {driver, "driver"}} {
		if _, err := second.Visible(ctx, id, caller); err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range []string{"matched", "cancelled"} {
		if _, err := second.Transition(ctx, id, status, "stranger"); !errors.Is(err, errRideNotFound) {
			t.Fatal("foreign transition", err)
		}
	}
	if _, err := second.Visible(ctx, id, actor{"stranger", "guest"}); !errors.Is(err, errRideNotFound) {
		t.Fatal("foreign read", err)
	}
	if ride, err := second.Transition(ctx, id, "matched", driver); err != nil || ride.Status != "matched" || ride.DriverID != driver {
		t.Fatalf("transition = %+v, %v", ride, err)
	}
	if _, err := first.Transition(ctx, id, "cancelled", "synthetic"); !errors.Is(err, errRideConflict) {
		t.Fatalf("duplicate transition error = %v", err)
	}
	if err := first.client.PExpire(ctx, storeKey("driver-lock", driver), 100*time.Millisecond).Err(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := second.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := first.client.Del(context.Background(), storeKey("ride", other.ID), storeKey("offer", other.ID)).Err(); err != nil {
			t.Error(err)
		}
	})
	if err := first.client.Del(ctx, storeKey("offer", other.ID)).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Visible(ctx, other.ID, actor{driver, "driver"}); !errors.Is(err, errRideNotFound) {
		t.Fatal("expired offer visible", err)
	}
	if _, err := second.Transition(ctx, other.ID, "matched", driver); !errors.Is(err, errRideConflict) {
		t.Fatal("expired offer accepted")
	}
}

// Simulate a transport losing the reply after Redis has committed.
type lostCreateReply struct{ RideStore }

func (s lostCreateReply) Create(ctx context.Context, ride Ride) error {
	if err := s.RideStore.Create(ctx, ride); err != nil {
		return err
	}
	return context.DeadlineExceeded
}

func TestRedisAmbiguousCreateAndReassignedDriver(t *testing.T) {
	ctx := t.Context()
	connect := func() *RedisRideStore {
		store, err := NewRedisRideStore(ctx, os.Getenv("REDIS_URL"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := store.Close(); err != nil {
				t.Error(err)
			}
		})
		return store
	}
	first, second := connect(), connect()
	id := fmt.Sprintf("timeout-%d", time.Now().UnixNano())
	driver := id + "-driver"
	ride := Ride{ID: id, UserID: "synthetic", Status: "requested", DriverID: driver}
	other := Ride{ID: id + "-new", Status: "requested", DriverID: driver}
	t.Cleanup(func() {
		keys := append(rideKeys(id, driver), rideKeys(other.ID, driver)...)
		if err := first.client.Del(context.Background(), keys...).Err(); err != nil {
			t.Error(err)
		}
	})
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := first.Create(cancelled, ride); err == nil {
		t.Fatal("cancelled write succeeded")
	}
	if n, err := second.client.Exists(ctx, rideKeys(id, driver)...).Result(); err != nil || n != 0 {
		t.Fatalf("failed write left %d keys: %v", n, err)
	}
	if err := (lostCreateReply{first}).Create(ctx, ride); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if saved, err := second.Get(ctx, id); err != nil || saved != ride {
		t.Fatalf("lost ride: %v %v", saved, err)
	}
	if err := second.Create(ctx, other); !errors.Is(err, errDriverBusy) {
		t.Fatal("lost reservation")
	}
	if err := second.client.Del(ctx, storeKey("driver-lock", driver)).Err(); err != nil {
		t.Fatal(err)
	}
	if err := second.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Transition(ctx, id, "matched", driver); !errors.Is(err, errRideConflict) {
		t.Fatal("accepted stale reservation")
	}
	if _, err := first.Transition(ctx, id, "cancelled", "synthetic"); err != nil {
		t.Fatal(err)
	}
	if got, err := second.Transition(ctx, other.ID, "matched", driver); err != nil || got.DriverID != driver {
		t.Fatalf("lost competing reservation %v %v", got, err)
	}
}
