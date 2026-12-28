package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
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
	errDriverBusy   = errors.New("driver unavailable")
	errRideConflict = errors.New("ride is not transitionable")
)

// RideStore owns the short-lived matching state and atomic driver offers.
type RideStore interface {
	Create(context.Context, Ride) error
	Get(context.Context, string) (Ride, error)
	Visible(context.Context, string, actor) (Ride, error)
	Transition(context.Context, string, string, string) (Ride, error)

	Ready(context.Context) error
}

type reservation struct {
	rideID  string
	expires time.Time
}

func validAssignment(ride Ride) bool {
	return (ride.Status == "requested" && ride.DriverID == "") || strings.TrimSpace(ride.DriverID) != ""
}

type memoryRideStore struct {
	mu    sync.Mutex
	rides map[string]Ride
	locks map[string]reservation
}

// NewMemoryRideStore returns an isolated development adapter.
func NewMemoryRideStore() RideStore {
	return &memoryRideStore{rides: make(map[string]Ride), locks: make(map[string]reservation)}
}

func (s *memoryRideStore) Create(_ context.Context, ride Ride) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validAssignment(ride) {
		return errRideConflict
	}
	if _, exists := s.rides[ride.ID]; exists {
		return errRideConflict
	}
	if ride.DriverID != "" {
		now := time.Now()
		if s.locks[ride.DriverID].expires.After(now) {
			return errDriverBusy
		}
		s.locks[ride.DriverID] = reservation{ride.ID, now.Add(offerTTL)}
	}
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

func (s *memoryRideStore) Transition(_ context.Context, id, status, subject string) (Ride, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ride, ok := s.rides[id]
	if !ok {
		return Ride{}, errRideNotFound
	}
	if subject == "" || (status == "cancelled" && ride.UserID != subject) || (status == "matched" && ride.DriverID != subject) {
		return Ride{}, errRideNotFound
	}
	if ride.Status != "requested" {
		return Ride{}, errRideConflict
	}
	lock := s.locks[ride.DriverID]
	owned := ride.DriverID != "" && lock.rideID == id && lock.expires.After(time.Now())
	if status == "matched" && !owned {
		return Ride{}, errRideConflict
	}
	if status == "cancelled" {
		if owned {
			delete(s.locks, ride.DriverID)
		}
		ride.DriverID = ""
	}
	ride.Status = status
	s.rides[id] = ride
	return ride, nil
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

// Write the ride first. A lost reply must never trigger a compensating unlock.
// Replaying the identical creation does not extend either deadline.
var createScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if current == ARGV[1] then return 1 end
if current then return -1 end
if ARGV[3] ~= '' and redis.call('EXISTS', KEYS[2]) == 1 then return 0 end
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[4])
if ARGV[3] ~= '' then
  redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[5])
  redis.call('SET', KEYS[3], ARGV[3], 'PX', ARGV[5])
end
return 1
`)

func rideKeys(id, driver string) []string {
	return []string{storeKey("ride", id), storeKey("driver-lock", driver), storeKey("offer", id)}
}

func (s *RedisRideStore) Create(ctx context.Context, ride Ride) error {
	if !validAssignment(ride) {
		return errRideConflict
	}
	data, err := json.Marshal(ride)
	if err != nil {
		return err
	}
	result, err := createScript.Run(ctx, s.client, rideKeys(ride.ID, ride.DriverID), data, ride.ID, ride.DriverID, rideTTL.Milliseconds(), offerTTL.Milliseconds()).Int()
	if err != nil {
		return err
	}
	switch result {
	case 1:
		return nil
	case 0:
		return errDriverBusy
	default:
		return errRideConflict
	}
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
if ARGV[4] == '' or (ARGV[1] == 'cancelled' and ride.userId ~= ARGV[4])
  or (ARGV[1] == 'matched' and ride.driverId ~= ARGV[4]) then return {0, ''} end
if ride.status ~= 'requested' then return {1, ''} end
local owned = ride.driverId and ride.driverId == ARGV[2]
  and redis.call('GET', KEYS[2]) == ARGV[3]
  and redis.call('GET', KEYS[3]) == ride.driverId
if ARGV[1] == 'matched' and not owned then return {1, ''} end
if ARGV[1] == 'cancelled' then
  if owned then redis.call('DEL', KEYS[2], KEYS[3]) end
  ride.driverId = nil
end
ride.status = ARGV[1]
local updated = cjson.encode(ride)
redis.call('SET', KEYS[1], updated, 'KEEPTTL')
return {2, updated}
`)

func (s *RedisRideStore) Transition(ctx context.Context, id, status, subject string) (Ride, error) {
	// Resolve the hashed driver key; the script rechecks both ownership directions.
	current, err := s.Get(ctx, id)
	if err != nil {
		return Ride{}, err
	}
	result, err := transitionScript.Run(ctx, s.client, rideKeys(id, current.DriverID), status, current.DriverID, id, subject).Slice()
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

func (s *RedisRideStore) Ready(ctx context.Context) error { return s.client.Ping(ctx).Err() }

func (s *memoryRideStore) Visible(_ context.Context, id string, caller actor) (Ride, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ride, ok := s.rides[id]
	if ok && caller.subject != "" {
		if caller.role == "guest" && ride.UserID == caller.subject {
			return ride, nil
		}
		if caller.role == "driver" && ride.DriverID == caller.subject {
			lock := s.locks[ride.DriverID]
			if ride.Status == "matched" || (ride.Status == "requested" && lock.rideID == id && lock.expires.After(time.Now())) {
				return ride, nil
			}
		}
	}
	return Ride{}, errRideNotFound
}

var visibleScript = redis.NewScript(`
local data=redis.call('GET',KEYS[1])
if not data or ARGV[2]=='' then return nil end
local ride=cjson.decode(data)
if ARGV[1]=='guest' and ride.userId==ARGV[2] then return data end
if ARGV[1]=='driver' and ride.driverId==ARGV[2] then
 if ride.status=='matched' then return data end
 if ride.status=='requested' and redis.call('GET',KEYS[2])==ride.id and redis.call('GET',KEYS[3])==ARGV[2] then return data end
end
return nil
`)

func (s *RedisRideStore) Visible(ctx context.Context, id string, caller actor) (Ride, error) {
	data, err := visibleScript.Run(ctx, s.client, rideKeys(id, caller.subject), caller.role, caller.subject).Text()
	if errors.Is(err, redis.Nil) {
		return Ride{}, errRideNotFound
	}
	if err != nil {
		return Ride{}, err
	}
	var ride Ride
	err = json.Unmarshal([]byte(data), &ride)
	return ride, err
}
