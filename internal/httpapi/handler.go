package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NewHandler returns the service's basic operational endpoints.
type Ride struct {
	ID       string `json:"id"`
	UserID   string `json:"userId"`
	Status   string `json:"status"`
	DriverID string `json:"driverId,omitempty"`
}

type Candidate struct {
	DriverID   string  `json:"driverId"`
	DistanceKM float64 `json:"distanceKm"`
}
type LocationClient interface {
	Nearby(context.Context, float64, float64) ([]Candidate, error)
}
type httpLocationClient struct {
	baseURL string
	client  *http.Client
}

func (c httpLocationClient) Nearby(ctx context.Context, lat, lng float64) ([]Candidate, error) {
	endpoint := c.baseURL + "/v1/location/nearby?lat=" + strconv.FormatFloat(lat, 'f', -1, 64) + "&lng=" + strconv.FormatFloat(lng, 'f', -1, 64) + "&radiusKm=5"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	response, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("location service returned %d", response.StatusCode)
	}
	var payload struct {
		Items []Candidate `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Items, nil
}

var rides = struct {
	sync.RWMutex
	items map[string]Ride
}{items: map[string]Ride{}}

func NewHandler() http.Handler {
	return NewHandlerWithLocationClient(httpLocationClient{baseURL: strings.TrimRight(envOr("LOCATION_SERVICE_URL", "http://location-service:8080"), "/"), client: &http.Client{Timeout: 1500 * time.Millisecond}})
}

func NewHandlerWithLocationClient(locationClient LocationClient) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", statusHandler)
	mux.HandleFunc("GET /ready", statusHandler)
	mux.HandleFunc("GET /metrics", metricsHandler)
	mux.HandleFunc("POST /v1/rides/request", func(w http.ResponseWriter, r *http.Request) { requestRide(w, r, locationClient) })
	mux.HandleFunc("GET /v1/rides/{id}", getRide)
	mux.HandleFunc("POST /v1/rides/{id}/accept", transitionRide("matched"))
	mux.HandleFunc("POST /v1/rides/{id}/cancel", transitionRide("cancelled"))
	return requestIDMiddleware(mux)
}

func requestRide(w http.ResponseWriter, r *http.Request, locationClient LocationClient) {
	var input struct {
		UserID    string  `json:"userId"`
		PickupLat float64 `json:"pickupLat"`
		PickupLng float64 `json:"pickupLng"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || input.UserID == "" || len(input.UserID) > 100 || input.PickupLat < -90 || input.PickupLat > 90 || input.PickupLng < -180 || input.PickupLng > 180 {
		writeJSON(w, 400, map[string]string{"error": "invalid_ride_request"})
		return
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		writeJSON(w, 500, map[string]string{"error": "id_generation_failed"})
		return
	}
	ride := Ride{ID: hex.EncodeToString(id[:]), UserID: input.UserID, Status: "requested"}
	if candidates, err := locationClient.Nearby(r.Context(), input.PickupLat, input.PickupLng); err == nil && len(candidates) > 0 {
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].DistanceKM < candidates[j].DistanceKM })
		ride.Status = "matched"
		ride.DriverID = candidates[0].DriverID
	}
	rides.Lock()
	rides.items[ride.ID] = ride
	rides.Unlock()
	writeJSON(w, 201, ride)
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
func getRide(w http.ResponseWriter, r *http.Request) {
	rides.RLock()
	ride, ok := rides.items[r.PathValue("id")]
	rides.RUnlock()
	if !ok {
		writeJSON(w, 404, map[string]string{"error": "ride_not_found"})
		return
	}
	writeJSON(w, 200, ride)
}
func transitionRide(status string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rides.Lock()
		defer rides.Unlock()
		id := r.PathValue("id")
		ride, ok := rides.items[id]
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "ride_not_found"})
			return
		}
		if ride.Status != "requested" {
			writeJSON(w, 409, map[string]string{"error": "ride_not_transitionable"})
			return
		}
		ride.Status = status
		rides.items[id] = ride
		writeJSON(w, 200, ride)
	}
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func statusHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func metricsHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = fmt.Fprintln(w, "# HELP matching_service_up Whether the matching service is running.")
	_, _ = fmt.Fprintln(w, "# TYPE matching_service_up gauge")
	_, _ = fmt.Fprintln(w, "matching_service_up 1")
}

func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			http.Error(w, "request identifier unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Request-ID", hex.EncodeToString(id[:]))
		next.ServeHTTP(w, r)
	})
}
