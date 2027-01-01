package svc

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openpak/xbl/internal/ident"
)

type stubDir struct {
	user *ident.User
}

func (d stubDir) ByAccount(_ context.Context, _ string) (*ident.User, error)  { return d.user, nil }
func (d stubDir) ByXUID(_ context.Context, _ uint64) (*ident.User, error)     { return d.user, nil }
func (d stubDir) ByGamertag(_ context.Context, _ string) (*ident.User, error) { return d.user, nil }

func TestUserStatsBatchAndGet(t *testing.T) {
	const xuid uint64 = 2574500013247750
	const xuidStr = "2574500013247750"
	p := &People{
		Auth: func(_ *http.Request) (*Caller, error) {
			return &Caller{Account: "acct-1", XUID: xuid, Title: "2047319603"}, nil
		},
		Dir: stubDir{user: &ident.User{AccountID: "acct-1", XUID: xuid, Gamertag: "PlayerOne"}},
	}

	// 1. Batch read with requestedusers and requestedscids (Bedrock v1.26.71 post-sign-in query).
	body, _ := json.Marshal(map[string]any{
		"requestedusers": []string{xuidStr},
		"requestedscids": []map[string]any{
			{"scid": "4fc10100-5f7a-4470-899b-280835760c07", "requestedstats": []string{"MinutesPlayed", "BlockBrokenTotal"}},
			{"scid": "00000000-0000-0000-0000-00007a079e33", "requestedstats": []string{"DistanceTravelled"}},
		},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "https://userstats.xboxlive.com/batch?operation=read", bytes.NewReader(body))
	p.UserStats(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Groups []any `json:"groups"`
		Users  []struct {
			XUID  string `json:"xuid"`
			SCIDs []struct {
				SCID  string `json:"scid"`
				Stats []any  `json:"stats"`
			} `json:"scids"`
		} `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Users) != 1 || got.Users[0].XUID != xuidStr {
		t.Fatalf("users=%+v, want 1 user %s", got.Users, xuidStr)
	}
	if len(got.Users[0].SCIDs) != 2 || got.Users[0].SCIDs[0].SCID != "4fc10100-5f7a-4470-899b-280835760c07" || got.Users[0].SCIDs[1].SCID != "00000000-0000-0000-0000-00007a079e33" {
		t.Fatalf("scids=%+v", got.Users[0].SCIDs)
	}
	if got.Users[0].SCIDs[0].Stats == nil || len(got.Users[0].SCIDs[0].Stats) != 0 {
		t.Fatalf("expected non-nil empty stats array, got %#v", got.Users[0].SCIDs[0].Stats)
	}

	// 2. Empty batch body still populates the caller's XUID so users is never empty.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "https://userstats.xboxlive.com/batch?operation=read", bytes.NewReader([]byte(`{}`)))
	p.UserStats(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("fallback status=%d", rec2.Code)
	}
	var got2 struct {
		Users []struct {
			XUID  string `json:"xuid"`
			SCIDs []any  `json:"scids"`
		} `json:"users"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &got2); err != nil {
		t.Fatalf("unmarshal fallback: %v", err)
	}
	if len(got2.Users) != 1 || got2.Users[0].XUID != xuidStr || got2.Users[0].SCIDs == nil {
		t.Fatalf("fallback users=%+v", got2.Users)
	}

	// 3. Single-user GET /users/xuid(...)/scids/{scid}/stats/... returns caller XUID + SCID.
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodGet, "https://userstats.xboxlive.com/users/xuid("+xuidStr+")/scids/4fc10100-5f7a-4470-899b-280835760c07/stats/MinutesPlayed", nil)
	p.UserStats(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("get status=%d", rec3.Code)
	}
	var got3 struct {
		Users []struct {
			XUID  string `json:"xuid"`
			SCIDs []struct {
				SCID  string `json:"scid"`
				Stats []any  `json:"stats"`
			} `json:"scids"`
		} `json:"users"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &got3); err != nil {
		t.Fatalf("unmarshal get: %v", err)
	}
	if len(got3.Users) != 1 || got3.Users[0].XUID != xuidStr || len(got3.Users[0].SCIDs) != 1 || got3.Users[0].SCIDs[0].SCID != "4fc10100-5f7a-4470-899b-280835760c07" {
		t.Fatalf("get body=%+v", got3)
	}
}
