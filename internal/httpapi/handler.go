package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

// NewHandler returns the service's basic operational endpoints.
type Ride struct {
	ID     string `json:"id"`
	UserID string `json:"userId"`
	Status string `json:"status"`
}

var rides = struct {
	sync.RWMutex
	items map[string]Ride
}{items: map[string]Ride{}}

func NewHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", statusHandler)
	mux.HandleFunc("GET /ready", statusHandler)
	mux.HandleFunc("GET /metrics", metricsHandler)
	mux.HandleFunc("POST /v1/rides/request", requestRide)
	mux.HandleFunc("GET /v1/rides/{id}", getRide)
	mux.HandleFunc("POST /v1/rides/{id}/accept", transitionRide("matched"))
	mux.HandleFunc("POST /v1/rides/{id}/cancel", transitionRide("cancelled"))
	return requestIDMiddleware(mux)
}

func requestRide(w http.ResponseWriter, r *http.Request) {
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
	rides.Lock()
	rides.items[ride.ID] = ride
	rides.Unlock()
	writeJSON(w, 201, ride)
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
