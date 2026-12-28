package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// NewHandler returns the service's basic operational endpoints.
type Ride struct {
	ID       string `json:"id"`
	UserID   string `json:"userId"`
	Status   string `json:"status"`
	DriverID string `json:"driverId,omitempty"`
}

const radiusKM = 5

type Candidate struct {
	DriverID   string   `json:"driverId"`
	DistanceKM *float64 `json:"distanceKm"`
}
type LocationClient interface {
	Nearby(context.Context, float64, float64) ([]Candidate, error)
}
type httpLocationClient struct {
	baseURL    string
	credential string
	client     *http.Client
}

func (c httpLocationClient) Nearby(ctx context.Context, lat, lng float64) ([]Candidate, error) {
	endpoint := c.baseURL + "/v1/location/nearby?lat=" + strconv.FormatFloat(lat, 'f', -1, 64) + "&lng=" + strconv.FormatFloat(lng, 'f', -1, 64) + "&radiusKm=" + strconv.Itoa(radiusKM)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.credential)
	response, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if response == nil || response.Body == nil {
		return nil, fmt.Errorf("empty location response")
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			slog.Error("close location response", "error", err)
		}
	}()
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

// NewHandlerWithRideStore fails startup without trusted public keys.
func NewHandlerWithRideStore(store RideStore) (http.Handler, error) {
	keys, err := loadKeys(os.Getenv("JWT_JWKS"))
	if err != nil {
		return nil, err
	}
	credential := os.Getenv("LOCATION_LOOKUP_TOKEN")
	if !regexp.MustCompile("^[A-Za-z0-9_-]{43,128}$").MatchString(credential) {
		return nil, errors.New("invalid LOCATION_LOOKUP_TOKEN")
	}
	location := httpLocationClient{
		baseURL:    strings.TrimRight(envOr("LOCATION_SERVICE_URL", "http://location-service:8080"), "/"),
		credential: credential,
		client:     &http.Client{Timeout: 1500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	return newHandler(location, store, keys.verify), nil
}

func newHandler(locationClient LocationClient, store RideStore, auth authenticate) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", statusHandler)
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if err := store.Ready(r.Context()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "matching_store_unavailable"})
			return
		}
		statusHandler(w, r)
	})
	mux.HandleFunc("GET /metrics", metricsHandler)
	mux.HandleFunc("POST /v1/rides/request", auth.require("guest", func(w http.ResponseWriter, r *http.Request, caller actor) {
		requestRide(w, r, locationClient, store, caller)
	}))
	mux.HandleFunc("GET /v1/rides/{id}", auth.require("", getRide(store)))
	mux.HandleFunc("POST /v1/rides/{id}/accept", auth.require("driver", transitionRide(store, "matched")))
	mux.HandleFunc("POST /v1/rides/{id}/cancel", auth.require("guest", transitionRide(store, "cancelled")))
	return requestIDMiddleware(mux)
}

func requestRide(w http.ResponseWriter, r *http.Request, locationClient LocationClient, store RideStore, caller actor) {
	var input struct {
		UserID    string   `json:"userId"`
		PickupLat *float64 `json:"pickupLat"`
		PickupLng *float64 `json:"pickupLng"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF ||
		strings.TrimSpace(input.UserID) == "" || len(input.UserID) > 100 ||
		input.PickupLat == nil || *input.PickupLat < -90 || *input.PickupLat > 90 ||
		input.PickupLng == nil || *input.PickupLng < -180 || *input.PickupLng > 180 {
		writeJSON(w, 400, map[string]string{"error": "invalid_ride_request"})
		return
	}
	if input.UserID != caller.subject {
		writeJSON(w, 403, map[string]string{"error": "forbidden"})
		return
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		writeJSON(w, 500, map[string]string{"error": "id_generation_failed"})
		return
	}
	ride := Ride{ID: hex.EncodeToString(id[:]), UserID: caller.subject, Status: "requested"}
	if candidates, err := locationClient.Nearby(r.Context(), *input.PickupLat, *input.PickupLng); err == nil && len(candidates) > 0 {
		for _, candidate := range eligibleCandidates(candidates) {
			offer := ride

			offer.DriverID = candidate.DriverID
			err := store.Create(r.Context(), offer)
			if errors.Is(err, errDriverBusy) {
				continue
			}
			if err != nil {
				writeStoreError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, offer)
			return
		}
	}
	if err := store.Create(r.Context(), ride); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "matching_store_unavailable"})
		return
	}
	writeJSON(w, 201, ride)
}

func eligibleCandidates(items []Candidate) []Candidate {
	nearest := make(map[string]float64)
	for _, item := range items {
		id, distance := item.DriverID, item.DistanceKM
		if id == "" || strings.TrimSpace(id) != id || distance == nil || !(*distance >= 0 && *distance <= radiusKM) {
			continue
		}
		if previous, ok := nearest[id]; !ok || *distance < previous {
			nearest[id] = *distance
		}
	}
	result := make([]Candidate, 0, len(nearest))
	for id, distance := range nearest {
		result = append(result, Candidate{DriverID: id, DistanceKM: &distance})
	}
	sort.Slice(result, func(i, j int) bool {
		if *result[i].DistanceKM == *result[j].DistanceKM {
			return result[i].DriverID < result[j].DriverID
		}
		return *result[i].DistanceKM < *result[j].DistanceKM
	})
	return result
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
func getRide(store RideStore) rideAction {
	return func(w http.ResponseWriter, r *http.Request, caller actor) {
		ride, err := store.Visible(r.Context(), r.PathValue("id"), caller)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ride)
	}
}
func transitionRide(store RideStore, status string) rideAction {
	return func(w http.ResponseWriter, r *http.Request, caller actor) {
		ride, err := store.Transition(r.Context(), r.PathValue("id"), status, caller.subject)
		if err != nil {
			writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ride)
	}
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errRideNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "ride_not_found"})
	case errors.Is(err, errRideConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "ride_not_transitionable"})
	default:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "matching_store_unavailable"})
	}
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("write response", "error", err)
		return
	}
}

func statusHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(`{"status":"ok"}`)); err != nil {
		slog.Error("write response", "error", err)
		return
	}
}

func metricsHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if _, err := fmt.Fprintln(w, "# HELP matching_service_up Whether the matching service is running."); err != nil {
		slog.Error("write response", "error", err)
		return
	}
	if _, err := fmt.Fprintln(w, "# TYPE matching_service_up gauge"); err != nil {
		slog.Error("write response", "error", err)
		return
	}
	if _, err := fmt.Fprintln(w, "matching_service_up 1"); err != nil {
		slog.Error("write response", "error", err)
		return
	}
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
