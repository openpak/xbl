package mpsd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openpak/xbl/internal/ident"
)

type fakeDir struct {
	users map[string]*ident.User
}

func (f fakeDir) ByAccount(_ context.Context, account string) (*ident.User, error) {
	return f.users[account], nil
}

func (f fakeDir) ByXUID(_ context.Context, xuid uint64) (*ident.User, error) {
	for _, u := range f.users {
		if u.XUID == xuid {
			return u, nil
		}
	}
	return &ident.User{XUID: xuid}, nil
}

func TestSearchHandleCreateAndQuery(t *testing.T) {
	u1 := &ident.User{AccountID: "acct-1", XUID: 2596583871592332, Gamertag: "SwitchTest"}
	svc := &Service{
		Auth: func(r *http.Request) (*Caller, error) {
			return &Caller{Account: u1.AccountID, XUID: u1.XUID, Title: "2105342780"}, nil
		},
		Dir: fakeDir{users: map[string]*ident.User{u1.AccountID: u1}},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// 1. Create MPSD GameSession01 session.
	sessPath := "/serviceconfigs/00000000-0000-0000-0000-00007D7CFB3C/sessionTemplates/GameSession01/sessions/SESS-1"
	putBody := `{"members":{"me":{"constants":{"system":{"initialize":true,"xuid":"2596583871592332"}},"properties":{"system":{"active":true}}}},"properties":{"custom":{"hostname":"SwitchTest"}}}`
	req := httptest.NewRequest(http.MethodPut, sessPath, bytes.NewBufferString(putBody))
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT session: got %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. Publish a search handle (Grounded Crossplay format).
	handleBody := `{
		"type": "search",
		"version": 1,
		"sessionRef": {"scid":"00000000-0000-0000-0000-00007D7CFB3C","templateName":"GameSession01","name":"SESS-1"},
		"searchAttributes": {
			"tags": ["gamesession01", "ver1631a33a", "public"],
			"strings": {"hostname": "SwitchTest", "mapname": "MultiplayerLobby"},
			"numbers": {"sessionmemory": 0}
		}
	}`
	req = httptest.NewRequest(http.MethodPost, "/handles", bytes.NewBufferString(handleBody))
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /handles (search): got %d (%s)", rec.Code, rec.Body.String())
	}

	// 3. Query search handles matching tag + string + number filter.
	queryBody := `{
		"type": "search",
		"scid": "00000000-0000-0000-0000-00007D7CFB3C",
		"templateName": "GameSession01",
		"filter": "tags/any(t:t eq 'public') and strings/hostname eq 'SwitchTest' and numbers/sessionmemory eq 0"
	}`
	req = httptest.NewRequest(http.MethodPost, "/handles/query", bytes.NewBufferString(queryBody))
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /handles/query: got %d (%s)", rec.Code, rec.Body.String())
	}
	var resp struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode query response: %v", err)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("expected 1 search result, got %d (%s)", len(resp.Results), rec.Body.String())
	}
	if resp.Results[0]["type"] != "search" {
		t.Fatalf("expected type=search, got %v", resp.Results[0]["type"])
	}

	// 4. Non-matching filter returns empty results.
	noMatch := `{"type":"search","scid":"00000000-0000-0000-0000-00007D7CFB3C","filter":"tags/any(t:t eq 'private')"}`
	req = httptest.NewRequest(http.MethodPost, "/handles/query", bytes.NewBufferString(noMatch))
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /handles/query (no match): got %d", rec.Code)
	}
	resp.Results = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Results) != 0 {
		t.Fatalf("expected 0 results for non-matching tag, got %d", len(resp.Results))
	}
}
