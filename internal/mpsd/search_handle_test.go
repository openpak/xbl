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

func TestMPSD64BitWebRTCNetworkIDPreserved(t *testing.T) {
	u1 := &ident.User{AccountID: "acct-host", XUID: 2596583871592332, Gamertag: "SwitchTest"}
	u2 := &ident.User{AccountID: "acct-join", XUID: 2661945393751134, Gamertag: "WiiUTest"}
	caller := u1
	svc := &Service{
		Auth: func(r *http.Request) (*Caller, error) {
			return &Caller{Account: caller.AccountID, XUID: caller.XUID, Title: "1639060910"}, nil
		},
		Dir: fakeDir{users: map[string]*ident.User{u1.AccountID: u1, u2.AccountID: u2}},
		Friends: func(_ context.Context, _ string) ([]string, error) {
			return []string{u1.AccountID}, nil
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	const wantNetID = "15992714588439526294"
	sessPath := "/serviceconfigs/00000000-0000-0000-0000-000061b215ae/sessionTemplates/BadgerLobby_4p/sessions/1a070e84-0e84-49d0-89a4-8d9663345fc5"
	putBody := `{"members":{"me":{"constants":{"system":{"initialize":true,"xuid":"2596583871592332"}},"properties":{"system":{"active":true}}}},"properties":{"custom":{"WebRTCNetworkId":` + wantNetID + `,"SupportedConnections":[{"ConnectionType":3,"WebRTCNetworkId":` + wantNetID + `}]}}}`
	req := httptest.NewRequest(http.MethodPut, sessPath, bytes.NewBufferString(putBody))
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT session: got %d (%s)", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"WebRTCNetworkId":`+wantNetID)) {
		t.Fatalf("PUT response lost 64-bit WebRTCNetworkId precision: %s", rec.Body.String())
	}

	handleBody := `{"type":"activity","version":1,"sessionRef":{"scid":"00000000-0000-0000-0000-000061b215ae","templateName":"BadgerLobby_4p","name":"1a070e84-0e84-49d0-89a4-8d9663345fc5"}}`
	req = httptest.NewRequest(http.MethodPost, "/handles", bytes.NewBufferString(handleBody))
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /handles: got %d (%s)", rec.Code, rec.Body.String())
	}

	// Query from friend via owners.xuids and verify full 64-bit precision in relatedInfo.customProperties.
	caller = u2
	queryBody := `{"owners":{"xuids":["2596583871592332"]},"scid":"00000000-0000-0000-0000-000061b215ae","type":"activity"}`
	req = httptest.NewRequest(http.MethodPost, "/handles/query?include=relatedInfo,customProperties", bytes.NewBufferString(queryBody))
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /handles/query: got %d (%s)", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"WebRTCNetworkId":`+wantNetID)) {
		t.Fatalf("query response lost 64-bit WebRTCNetworkId precision: %s", rec.Body.String())
	}
}
