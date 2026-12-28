package httpapi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

type actor struct{ subject, role string }
type authenticate func(*http.Request) (actor, int)
type verificationKeys map[string]*ecdsa.PublicKey

var subjectID = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$")
var keyID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")

func loadKeys(raw string) (verificationKeys, error) {
	var set struct {
		Keys []struct {
			Kid, Kty, Crv, X, Y, Alg, Use string
			D                             json.RawMessage
		}
	}
	invalid := errors.New("JWT_JWKS requires unique public ES256 keys")
	if json.Unmarshal([]byte(raw), &set) != nil || len(set.Keys) == 0 {
		return nil, invalid
	}
	keys := verificationKeys{}
	for _, entry := range set.Keys {
		if !keyID.MatchString(entry.Kid) || keys[entry.Kid] != nil {
			return nil, invalid
		}
		if entry.Kty != "EC" || entry.Crv != "P-256" || entry.D != nil {
			return nil, invalid
		}
		if (entry.Alg != "" && entry.Alg != "ES256") || (entry.Use != "" && entry.Use != "sig") {
			return nil, invalid
		}
		x, errX := base64.RawURLEncoding.DecodeString(entry.X)
		y, errY := base64.RawURLEncoding.DecodeString(entry.Y)
		if errX != nil || errY != nil || len(x) != 32 || len(y) != 32 {
			return nil, invalid
		}
		// SEC 1 uncompressed form prefixes both 32-byte coordinates with 0x04.
		encoded := append([]byte{0x04}, x...)
		publicKey, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(encoded, y...))
		if err != nil {
			return nil, invalid
		}
		keys[entry.Kid] = publicKey
	}
	return keys, nil
}

func (keys verificationKeys) lookup(token *jwt.Token) (any, error) {
	id, valid := token.Header["kid"].(string)
	if !valid || keys[id] == nil {
		return nil, errors.New("unknown key")
	}
	return keys[id], nil
}

func (keys verificationKeys) verify(r *http.Request) (actor, int) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 {
		return actor{}, http.StatusUnauthorized
	}
	claims, err := verifyAccess(raw, keys.lookup)
	subject, valid := claims["sub"].(string)
	if err != nil || !valid || !subjectID.MatchString(subject) {
		return actor{}, http.StatusUnauthorized
	}
	role, valid := claims["role"].(string)
	if !valid || (role != "guest" && role != "driver") {
		return actor{}, http.StatusForbidden
	}
	return actor{subject, role}, http.StatusOK
}

type rideAction func(http.ResponseWriter, *http.Request, actor)

func (auth authenticate) require(role string, action rideAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, status := auth(r)
		if status == http.StatusUnauthorized {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if status != http.StatusOK || (role != "" && caller.role != role) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		action(w, r, caller)
	}
}
