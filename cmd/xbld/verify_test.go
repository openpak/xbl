// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGroundedTitleAndXSTSVerify(t *testing.T) {
	e := newEnv(t)
	e.app.Auth.Titles["000000004027A245"] = "2105342780"

	authz, _ := e.signIn("alice")

	// Verify SpeechAccessibility setting is accepted cleanly.
	st, prof := e.jsonDo("GET", "profile.xboxlive.com", "/users/me/profile/settings?settings=Gamertag,SpeechAccessibility", nil, map[string]string{"Authorization": authz})
	if st != 200 {
		t.Fatalf("profile settings: %d %v", st, prof)
	}
	users, _ := prof["profileUsers"].([]any)
	if len(users) != 1 {
		t.Fatalf("expected 1 profileUser, got %v", prof)
	}

	// Verify /internal/v1/xsts/verify validates XBL3.0 headers and rejects bad keys.
	h := xstsVerifyHandler("secret-key", e.app.Auth, e.app.Dir, http.NotFoundHandler())
	body, _ := json.Marshal(map[string]string{"authorization": authz})

	req := httptest.NewRequest(http.MethodPost, "/internal/v1/xsts/verify", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("missing key status=%d, want 401", w.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/internal/v1/xsts/verify", bytes.NewReader(body))
	req.Header.Set("X-Internal-Key", "secret-key")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("valid verify status=%d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		AccountID string `json:"account_id"`
		XUID      string `json:"xuid"`
		Gamertag  string `json:"gamertag"`
		TitleID   string `json:"title_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.AccountID != "acct-alice" || out.XUID == "" || out.Gamertag == "" {
		t.Fatalf("unexpected verify response: %+v", out)
	}
}
