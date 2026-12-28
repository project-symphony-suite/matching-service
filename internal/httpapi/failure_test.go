package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocationResponses(t *testing.T) {
	for _, tc := range []struct {
		code    int
		body    string
		success bool
	}{{502, "", false}, {200, "{", false}, {200, "{\"items\":[{}]}", true}} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if request.Header.Get("Authorization") != "Bearer synthetic" {
				t.Error("missing workload token")
			}
			w.WriteHeader(tc.code)
			if _, err := io.WriteString(w, tc.body); err != nil {
				t.Error(err)
			}
		}))
		client := httpLocationClient{baseURL: s.URL, credential: "synthetic", client: s.Client()}
		items, err := client.Nearby(t.Context(), 0, 0)
		s.Close()
		if tc.success != (err == nil) || tc.success && len(items) != 1 {
			t.Errorf("status %d, items %v, error %v", tc.code, items, err)
		}
		if _, err := client.Nearby(t.Context(), 0, 0); err == nil {
			t.Fatal("closed server succeeded")
		}
	}
	client := httpLocationClient{baseURL: "bad://%", client: http.DefaultClient}
	if _, err := client.Nearby(t.Context(), 0, 0); err == nil {
		t.Fatal("invalid url succeeded")
	}
}
func TestGetRideAndInvalidInput(t *testing.T) {
	t.Setenv("LOCATION_SERVICE_URL", "http://example.test")
	store := NewMemoryRideStore()
	if err := store.Create(t.Context(), Ride{ID: "id", UserID: "rider", Status: "requested"}); err != nil {
		t.Fatal(err)
	}
	h := NewHandlerWithDependencies(fakeLocationClient{}, store)
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "id", "", 200}, {"GET", "missing", "", 404}, {"POST", "missing/accept", "", 404}, {"POST", "request", "{", 400}, {"POST", "request", "{\"userId\":\"a\",\"pickupLat\":91}", 400},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), tc.method, "/v1/rides/"+tc.path, strings.NewReader(tc.body)))
		if w.Code != tc.want {
			t.Errorf("%s: %d", tc.path, w.Code)
		}
	}
}
