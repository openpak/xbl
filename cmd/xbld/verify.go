// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/openpak/xbl/internal/xauth"
)

// xstsVerifyHandler serves POST /internal/v1/xsts/verify on the private
// internal listener so downstream services (such as openpak/playfab for
// LinkXboxAccount and LoginWithXbox) can verify XBL3.0 XSTS tokens without
// sharing xbl's HMAC signing key.
func xstsVerifyHandler(key string, auth *xauth.Service, dir xauth.Directory, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/xsts/verify" {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if key == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Key")), []byte(key)) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		var req struct {
			Authorization string `json:"authorization"`
			XboxToken     string `json:"xbox_token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_request"})
			return
		}
		hdr := req.Authorization
		if hdr == "" {
			hdr = req.XboxToken
		}
		c, err := auth.AuthenticateHeader(hdr)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_token"})
			return
		}
		u, err := dir.ByAccount(r.Context(), c.Account)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "account_unavailable"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"account_id":    c.Account,
			"xuid":          strconv.FormatUint(c.XUID, 10),
			"gamertag":      u.Gamertag,
			"title_id":      c.Title,
			"relying_party": c.RP,
		})
	})
}
