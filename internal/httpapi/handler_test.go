package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOperationalEndpoints(t *testing.T) {
	for _, path := range []string{"/health", "/ready"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			res := httptest.NewRecorder()

			NewHandler().ServeHTTP(res, req)

			if res.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", res.Code, http.StatusOK)
			}
			var body map[string]string
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if body["status"] != "ok" {
				t.Fatalf("status body = %q, want %q", body["status"], "ok")
			}
		})
	}
}

func TestMetricsEndpoint(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil)
	res := httptest.NewRecorder()

	NewHandler().ServeHTTP(res, req)

	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusOK)
	}
	if !strings.Contains(res.Body.String(), "matching_service_up 1") {
		t.Fatalf("metrics body missing service gauge: %q", res.Body.String())
	}
}

func TestUnknownPathReturnsNotFound(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing", nil)
	res := httptest.NewRecorder()

	NewHandler().ServeHTTP(res, req)

	if res.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusNotFound)
	}
}

func TestUnsupportedMethodReturnsMethodNotAllowed(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/health", nil)
	res := httptest.NewRecorder()

	NewHandler().ServeHTTP(res, req)

	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", res.Code, http.StatusMethodNotAllowed)
	}
}

func TestRequestIDIsGenerated(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health", nil)
	res := httptest.NewRecorder()

	NewHandler().ServeHTTP(res, req)

	if got := res.Header().Get("X-Request-ID"); got == "" {
		t.Fatal("X-Request-ID header is empty")
	}
}

func TestRideRequestLifecycle(t *testing.T) {
	handler := NewHandlerWithLocationClient(fakeLocationClient{})
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/rides/request", strings.NewReader(`{"userId":"rider","pickupLat":37.7,"pickupLng":-122.4}`)))
	if created.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body=%s", created.Code, created.Body.String())
	}
	var ride Ride
	if err := json.Unmarshal(created.Body.Bytes(), &ride); err != nil {
		t.Fatal(err)
	}
	accepted := httptest.NewRecorder()
	handler.ServeHTTP(accepted, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/rides/"+ride.ID+"/accept", nil))
	if accepted.Code != http.StatusNotFound || strings.Contains(accepted.Body.String(), "matched") {
		t.Fatalf("accept status = %d, body=%s", accepted.Code, accepted.Body.String())
	}
	duplicate := httptest.NewRecorder()
	handler.ServeHTTP(duplicate, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/rides/"+ride.ID+"/cancel", nil))
	if duplicate.Code != http.StatusOK {
		t.Fatalf("transition status = %d, want cancelled", duplicate.Code)
	}
}

type fakeLocationClient struct{}

func (fakeLocationClient) Nearby(context.Context, float64, float64) ([]Candidate, error) {
	return nil, nil
}

type candidateLocationClient struct{}

func (candidateLocationClient) Nearby(context.Context, float64, float64) ([]Candidate, error) {
	return []Candidate{{DriverID: "driver-1", DistanceKM: new(0.4)}, {DriverID: "driver-2", DistanceKM: new(1.2)}}, nil
}

func TestRideRequestSelectsNearestDriver(t *testing.T) {
	response := httptest.NewRecorder()
	NewHandlerWithLocationClient(candidateLocationClient{}).ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/rides/request", strings.NewReader(`{"userId":"rider","pickupLat":1,"pickupLng":2}`)))
	var ride Ride
	if err := json.Unmarshal(response.Body.Bytes(), &ride); err != nil {
		t.Fatal(err)
	}
	if ride.Status != "requested" || ride.DriverID != "driver-1" {
		t.Fatalf("ride = %+v, want nearest driver", ride)
	}
}

func TestRideRequestsAvoidAnAlreadyOfferedDriver(t *testing.T) {
	handler := NewHandlerWithLocationClient(candidateLocationClient{})
	for _, driver := range []string{"driver-1", "driver-2"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/rides/request", strings.NewReader(`{"userId":"rider","pickupLat":1,"pickupLng":2}`)))
		var ride Ride
		if err := json.Unmarshal(response.Body.Bytes(), &ride); err != nil || ride.DriverID != driver {
			t.Fatalf("ride = %+v, error = %v, want %s", ride, err, driver)
		}
	}
}

type failingRideStore struct{ RideStore }

func (failingRideStore) Ready(context.Context) error { return errors.New("redis unavailable") }
func (failingRideStore) Create(context.Context, Ride) error {
	return errors.New("redis unavailable")
}

func TestMatchingStoreFailureFailsClosed(t *testing.T) {
	handler := NewHandlerWithDependencies(candidateLocationClient{}, failingRideStore{NewMemoryRideStore()})
	for _, request := range []*http.Request{
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ready", nil),
		httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/rides/request", strings.NewReader(`{"userId":"rider","pickupLat":1,"pickupLng":2}`)),
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s status = %d, want 503", request.URL.Path, response.Code)
		}
	}
}

func TestRideRequestRequiresOneCompletePickup(t *testing.T) {
	store := &memoryRideStore{rides: make(map[string]Ride), locks: make(map[string]reservation)}
	handler := NewHandlerWithDependencies(candidateLocationClient{}, store)
	post := func(body string) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/rides/request", strings.NewReader(body))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res.Code
	}
	const zero = `{"userId":"rider","pickupLat":0,"pickupLng":0}`
	for _, body := range []string{
		`{"userId":"rider"}`,
		`{"userId":"rider","pickupLng":0}`,
		`{"userId":"rider","pickupLat":0}`,
		`{"userId":"rider","pickupLat":null,"pickupLng":0}`,
		`{"userId":"rider","pickupLat":0,"pickupLng":null}`,
		`{"userId":"  ","pickupLat":0,"pickupLng":0}`,
		`{"userId":"rider","pickupLat":91,"pickupLng":0}`,
		`{"userId":"rider","pickupLat":0,"pickupLng":-181}`,
		zero + " {}", zero + " null", zero + " garbage",
	} {
		if got := post(body); got != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", body, got)
		}
		if len(store.rides) != 0 || len(store.locks) != 0 {
			t.Fatalf("invalid request changed rides or driver offers: %s", body)
		}
	}
	if got := post(zero + " \n"); got != http.StatusCreated || len(store.rides) != 1 || len(store.locks) != 1 {
		t.Fatalf("explicit zero pickup: status %d, rides %d, offers %d", got, len(store.rides), len(store.locks))
	}
}

func TestEligibleCandidates(t *testing.T) {
	var items []Candidate
	if err := json.Unmarshal([]byte(`[
        {}, {"driverId":"missing"}, {"driverId":"null","distanceKm":null},
        {"driverId":" ","distanceKm":0}, {"driverId":"negative","distanceKm":-1},
        {"driverId":"outside","distanceKm":5.01}, {"driverId":"edge","distanceKm":5},
        {"driverId":"near","distanceKm":4}, {"driverId":"near","distanceKm":0},
        {"driverId":"near","distanceKm":1}
    ]`), &items); err != nil {
		t.Fatal(err)
	}
	items = append(items, Candidate{DriverID: "invalid", DistanceKM: new(math.NaN())})
	got := eligibleCandidates(items)
	if len(got) != 2 || got[0].DriverID != "near" || *got[0].DistanceKM != 0 || got[1].DriverID != "edge" {
		t.Fatalf("unexpected candidates: %v", got)
	}
}

func TestMemoryReservationOwnership(t *testing.T) {
	ctx := t.Context()
	store := NewMemoryRideStore()
	ride := Ride{ID: "a", Status: "requested", DriverID: "driver", UserID: "rider"}
	if err := store.Create(ctx, ride); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Transition(ctx, ride.ID, "matched", "driver"); err != nil || got.DriverID != "driver" {
		t.Fatalf("reservation: %v %v", got, err)
	}
	if err := store.Create(ctx, Ride{ID: "invalid", Status: "matched"}); !errors.Is(err, errRideConflict) {
		t.Fatal("driverless match")
	}
}

func TestCancelReleasesOnlyOwnReservation(t *testing.T) {
	ctx := t.Context()
	store := NewMemoryRideStore()
	ride := Ride{ID: "a", Status: "requested", DriverID: "driver", UserID: "rider"}
	if err := store.Create(ctx, ride); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, ride); !errors.Is(err, errRideConflict) {
		t.Fatal("duplicate overwrote reservation")
	}
	if got, err := store.Transition(ctx, ride.ID, "cancelled", "rider"); err != nil || got.DriverID != "" {
		t.Fatalf("cancel: %v %v", got, err)
	}
	ride.ID = "b"
	if err := store.Create(ctx, ride); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Transition(ctx, "a", "cancelled", "rider"); !errors.Is(err, errRideConflict) {
		t.Fatal("stale cancellation succeeded")
	}
	if got, err := store.Transition(ctx, "b", "matched", "driver"); err != nil || got.DriverID != "driver" {
		t.Fatalf("lost reservation: %v %v", got, err)
	}
}

func NewHandler() http.Handler { return NewHandlerWithLocationClient(fakeLocationClient{}) }
func NewHandlerWithLocationClient(client LocationClient) http.Handler {
	return NewHandlerWithDependencies(client, NewMemoryRideStore())
}
func NewHandlerWithDependencies(client LocationClient, store RideStore) http.Handler {
	return newHandler(client, store, func(r *http.Request) (actor, int) {
		if strings.HasSuffix(r.URL.Path, "/accept") {
			return actor{"driver", "driver"}, 200
		}
		return actor{"rider", "guest"}, 200
	})
}
