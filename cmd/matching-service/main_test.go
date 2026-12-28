package main

import (
	"context"
	"crypto/elliptic"
	"encoding/base64"
	"fmt"
	"go.uber.org/goleak"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }
func TestStartup(t *testing.T) {
	curve := elliptic.P256().Params()
	t.Setenv("LOCATION_LOOKUP_TOKEN", "temporary_lookup_token_for_synthetic_tests_only")
	t.Setenv("JWT_JWKS", fmt.Sprintf(`{"keys":[{"kid":"test","kty":"EC","crv":"P-256","x":"%s","y":"%s"}]}`, base64.RawURLEncoding.EncodeToString(curve.Gx.Bytes()), base64.RawURLEncoding.EncodeToString(curve.Gy.Bytes())))
	t.Setenv("HTTP_ADDR", "bad")
	if run(t.Context(), slog.Default()) == nil {
		t.Fatal("accepted invalid address")
	}
	t.Setenv("HTTP_ADDR", "127.0.0.1:8080")
	t.Setenv("REDIS_URL", "bad://%")
	if run(t.Context(), slog.Default()) == nil {
		t.Fatal("accepted invalid connection")
	}
	t.Setenv("REDIS_URL", "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, slog.Default()); err != nil {
		t.Fatal(err)
	}
}
func TestStartupFailure(t *testing.T) {
	if serve(t.Context(), &http.Server{Addr: "invalid"}) == nil {
		t.Fatal("expected bind error")
	}
}
func TestRequestLogging(t *testing.T) {
	w := httptest.NewRecorder()
	requestLogging(slog.Default(), http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
