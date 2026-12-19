package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"time"
)

// idp plays everyone who knows users: it signs tokens for whoever asks, it is
// the other half of an OIDC login, and an external authorization service that
// lets in "Authorization: pass NAME".
func idp() http.Handler {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	sign := func(claims map[string]any) string {
		claims["iat"], claims["exp"] = time.Now().Unix(), time.Now().Add(time.Hour).Unix()
		c, _ := json.Marshal(claims)
		body := b64([]byte(`{"alg":"RS256","kid":"k","typ":"JWT"}`)) + "." + b64(c)
		sum := sha256.Sum256([]byte(body))
		sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
		if err != nil {
			log.Fatal(err)
		}
		return body + "." + b64(sig)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"k","n":"%s","e":"%s"}]}`, b64(key.N.Bytes()), b64(big.NewInt(int64(key.E)).Bytes()))
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		claims := map[string]any{}
		for k, v := range r.URL.Query() {
			claims[k] = v[0]
		}
		fmt.Fprint(w, sign(claims))
	})
	mux.HandleFunc("/exchange", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		t := sign(map[string]any{"iss": "https://id.example.com", "sub": "olga", "aud": "shop"})
		fmt.Fprintf(w, `{"access_token":"%s","id_token":"%s","token_type":"Bearer","expires_in":3600}`, t, t)
	})
	mux.HandleFunc("/check/", func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutPrefix(r.Header.Get("Authorization"), "pass ")
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("X-User", name)
	})
	return mux
}
