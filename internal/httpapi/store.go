package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	rideTTL  = 5 * time.Minute
	offerTTL = 30 * time.Second
)

var (
	errRideNotFound = errors.New("ride not found")
	errRideConflict = errors.New("ride is not transitionable")
)

// RideStore owns the short-lived matching state and atomic driver offers.
type RideStore interface {
	Create(context.Context, Ride) error
	Get(context.Context, string) (Ride, error)
	Transition(context.Context, string, string) (Ride, error)
	Offer(context.Context, string, string) (bool, error)
	Ready(context.Context) error
}

type memoryRideStore struct {
	mu    sync.Mutex
	rides map[string]Ride
	locks map[string]time.Time
}

// NewMemoryRideStore returns an isolated development adapter.
func NewMemoryRideStore() RideStore {
	return &memoryRideStore{rides: make(map[string]Ride), locks: make(map[string]time.Time)}
}

func (s *memoryRideStore) Create(_ context.Context, ride Ride) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rides[ride.ID] = ride
	return nil
}

func (s *memoryRideStore) Get(_ context.Context, id string) (Ride, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ride, ok := s.rides[id]
	if !ok {
		return Ride{}, errRideNotFound
	}
	return ride, nil
}

func (s *memoryRideStore) Transition(_ context.Context, id, status string) (Ride, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ride, ok := s.rides[id]
	if !ok {
		return Ride{}, errRideNotFound
	}
	if ride.Status != "requested" {
		return Ride{}, errRideConflict
	}
	ride.Status = status
	s.rides[id] = ride
	return ride, nil
}

func (s *memoryRideStore) Offer(_ context.Context, _ string, driverID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if until := s.locks[driverID]; until.After(time.Now()) {
		return false, nil
	}
	s.locks[driverID] = time.Now().Add(offerTTL)
	return true, nil
}

func (s *memoryRideStore) Ready(context.Context) error { return nil }

// RedisRideStore shares expiring rides and driver offers across matching instances.
type RedisRideStore struct{ client *redis.Client }

// NewRedisRideStore connects to the configured Redis endpoint.
func NewRedisRideStore(ctx context.Context, address string) (*RedisRideStore, error) {
	options, err := redis.ParseURL(address)
	if err != nil {
		return nil, err
	}
	client := redis.NewClient(options)
	if err := client.Ping(ctx).Err(); err != nil {
		return nil, errors.Join(err, client.Close())
	}
	return &RedisRideStore{client: client}, nil
}

// Close releases the Redis connection pool.
func (s *RedisRideStore) Close() error { return s.client.Close() }

func storeKey(kind, id string) string {
	digest := sha256.Sum256([]byte(id))
	return "ps:matching:" + kind + ":v1:" + hex.EncodeToString(digest[:])
}

func (s *RedisRideStore) Create(ctx context.Context, ride Ride) error {
	data, err := json.Marshal(ride)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, storeKey("ride", ride.ID), data, rideTTL).Err()
}

func (s *RedisRideStore) Get(ctx context.Context, id string) (Ride, error) {
	data, err := s.client.Get(ctx, storeKey("ride", id)).Bytes()
	if errors.Is(err, redis.Nil) {
		return Ride{}, errRideNotFound
	}
	if err != nil {
		return Ride{}, err
	}
	var ride Ride
	err = json.Unmarshal(data, &ride)
	return ride, err
}

var transitionScript = redis.NewScript(`
local data = redis.call('GET', KEYS[1])
if not data then return {0, ''} end
local ride = cjson.decode(data)
if ride.status ~= 'requested' then return {1, ''} end
ride.status = ARGV[1]
local updated = cjson.encode(ride)
redis.call('SET', KEYS[1], updated, 'KEEPTTL')
return {2, updated}
`)

func (s *RedisRideStore) Transition(ctx context.Context, id, status string) (Ride, error) {
	result, err := transitionScript.Run(ctx, s.client, []string{storeKey("ride", id)}, status).Slice()
	if err != nil {
		return Ride{}, err
	}
	if len(result) != 2 {
		return Ride{}, errors.New("invalid transition result")
	}
	switch result[0] {
	case int64(0):
		return Ride{}, errRideNotFound
	case int64(1):
		return Ride{}, errRideConflict
	case int64(2):
		data, ok := result[1].(string)
		if !ok {
			return Ride{}, errors.New("invalid transition payload")
		}
		var ride Ride
		err = json.Unmarshal([]byte(data), &ride)
		return ride, err
	default:
		return Ride{}, errors.New("invalid transition status")
	}
}

var offerScript = redis.NewScript(`
if not redis.call('SET', KEYS[1], ARGV[1], 'NX', 'PX', ARGV[3]) then return 0 end
redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[3])
return 1
`)

func (s *RedisRideStore) Offer(ctx context.Context, rideID, driverID string) (bool, error) {
	result, err := offerScript.Run(ctx, s.client,
		[]string{storeKey("driver-lock", driverID), storeKey("offer", rideID)},
		rideID, driverID, offerTTL.Milliseconds(),
	).Int()
	return result == 1, err
}

func (s *RedisRideStore) Ready(ctx context.Context) error { return s.client.Ping(ctx).Err() }
