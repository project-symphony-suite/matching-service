package httpapi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	riderID  = "00000000-0000-4000-8000-000000000001"
	driverID = "00000000-0000-4000-8000-000000000002"
	otherID  = "00000000-0000-4000-8000-000000000003"
)

type nearbyDriver struct{ calls int }

func (location *nearbyDriver) Nearby(context.Context, float64, float64) ([]Candidate, error) {
	location.calls++
	return []Candidate{{DriverID: driverID, DistanceKM: new(0.4)}}, nil
}

func TestRideAuthorization(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	coordinate := func(value []byte) string { return base64.RawURLEncoding.EncodeToString(value) }
	point, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	public := map[string]string{"kid": "lab", "kty": "EC", "crv": "P-256", "x": coordinate(point[1:33]), "y": coordinate(point[33:])}
	raw, err := json.Marshal(map[string][]map[string]string{"keys": {public}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("JWT_JWKS", string(raw))
	t.Setenv("LOCATION_LOOKUP_TOKEN", "")
	if _, err := NewHandlerWithRideStore(NewMemoryRideStore()); err == nil {
		t.Fatal("missing workload token accepted")
	}
	t.Setenv("LOCATION_LOOKUP_TOKEN", strings.Repeat("x", 43))
	if _, err := NewHandlerWithRideStore(NewMemoryRideStore()); err != nil {
		t.Fatal(err)
	}
	keys, err := loadKeys(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	location := &nearbyDriver{}
	handler := newHandler(location, NewMemoryRideStore(), keys.verify)
	sign := func(subject, role string, overrides jwt.MapClaims) string {
		now := time.Now().Unix()
		claims := jwt.MapClaims{"sub": subject, "role": role, "iat": now, "exp": now + 60, "iss": "identity-service", "aud": "symphony-api"}
		for name, value := range overrides {
			claims[name] = value
		}
		token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
		token.Header["kid"] = "lab"
		signed, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + signed
	}
	request := func(method, path, authorization, body string, want int) Ride {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/v1/rides/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", authorization)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s %s got %d want %d", method, path, response.Code, want)
		}
		var ride Ride
		if want < 300 {
			if err := json.Unmarshal(response.Body.Bytes(), &ride); err != nil {
				t.Fatal(err)
			}
		}
		return ride
	}
	const body = `{"userId":"` + riderID + `","pickupLat":0,"pickupLng":0}`
	rider := sign(riderID, "guest", nil)
	driver := sign(driverID, "driver", nil)
	stranger := sign(otherID, "guest", nil)
	wrongDriver := sign(otherID, "driver", nil)
	request("POST", "request", "", body, 401)
	for _, claims := range []jwt.MapClaims{{"aud": "other"}, {"iss": "other"}, {"exp": 1}, {"iat": nil}, {"nbf": nil}, {"nbf": 1.25}, {"sub": "invalid"}, {"exp": time.Now().Unix() + 1000}} {
		request("POST", "request", sign(riderID, "guest", claims), body, 401)
	}
	request("POST", "request", stranger, body, 403)
	request("POST", "request", driver, body, 403)
	if location.calls != 0 {
		t.Fatal("denied request reached location")
	}
	ride := request("POST", "request", rider, body, 201)
	request("GET", ride.ID, stranger, "", 404)
	request("GET", ride.ID, wrongDriver, "", 404)
	request("GET", ride.ID, driver, "", 200)
	request("POST", ride.ID+"/accept", rider, "", 403)
	request("POST", ride.ID+"/cancel", stranger, "", 404)
	request("POST", ride.ID+"/accept", wrongDriver, "", 404)
	if request("GET", ride.ID, rider, "", 200) != ride {
		t.Fatal("denied write changed ride")
	}
	if request("POST", ride.ID+"/accept", driver, "", 200).Status != "matched" {
		t.Fatal("offer lost")
	}
	request("GET", ride.ID, driver, "", 200)
}

func TestInvalidVerificationKeys(t *testing.T) {
	for _, raw := range []string{"", `{"keys":[]}`, `{"keys":[{}]}`, `{"keys":[{"kid":"a","kty":"EC","crv":"P-256","x":"?","y":"?"}]}`} {
		t.Setenv("JWT_JWKS", raw)
		if _, err := NewHandlerWithRideStore(NewMemoryRideStore()); err == nil {
			t.Fatal("accepted invalid verification keys")
		}
	}
}
