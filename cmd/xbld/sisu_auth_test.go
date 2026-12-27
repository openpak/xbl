package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSISUAuthenticateOAuthPKCEFlow(t *testing.T) {
	e := newEnv(t)
	e.app.Auth.Titles["000000004027A245"] = "2105342780"

	// 1. Acquire device token.
	st, dev := e.jsonDo("POST", "device.auth.xboxlive.com", "/device/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "ProofOfPossession", "Id": "{dev-grounded}", "DeviceType": "Nintendo"},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("device auth: %d %v", st, dev)
	}
	devTok := dev["Token"].(string)

	// 2. POST sisu.xboxlive.com/authenticate with PKCE S256 and lowercase AppId.
	verifier := "test-pkce-verifier-0123456789abcdef0123456789"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	body, _ := json.Marshal(map[string]any{
		"AppId":       "000000004027a245",
		"DeviceToken": devTok,
		"Offers":      []string{"xboxlive.signin", "offline_access"},
		"Query": map[string]string{
			"code_challenge":        challenge,
			"code_challenge_method": "S256",
			"prompt":                "select_account",
			"state":                 "state-xyz",
		},
		"RedirectUri": "https://login.live.com/oauth20_desktop.srf",
		"Sandbox":     "RETAIL",
		"TitleId":     "2105342780",
		"TokenType":   "code",
	})
	req := httptest.NewRequest(http.MethodPost, "https://sisu.xboxlive.com/authenticate", bytes.NewReader(body))
	req.Host = "sisu.xboxlive.com"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sisu /authenticate: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-SessionId") == "" {
		t.Fatalf("expected X-SessionId response header")
	}
	var authResp struct {
		MsaOauthRedirect     string            `json:"MsaOauthRedirect"`
		MsaRequestParameters map[string]string `json:"MsaRequestParameters"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &authResp); err != nil {
		t.Fatalf("decode sisu /authenticate: %v", err)
	}
	u, err := url.Parse(authResp.MsaOauthRedirect)
	if err != nil || u.Host != "login.live.com" || u.Path != "/oauth20_authorize.srf" {
		t.Fatalf("unexpected MsaOauthRedirect: %q", authResp.MsaOauthRedirect)
	}

	// 3. GET login.live.com/oauth20_authorize.srf renders sign-in page.
	getReq := httptest.NewRequest(http.MethodGet, authResp.MsaOauthRedirect, nil)
	getReq.Host = "login.live.com"
	getRec := httptest.NewRecorder()
	e.app.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "Sign in with OpenPak") {
		t.Fatalf("GET /oauth20_authorize.srf: %d %s", getRec.Code, getRec.Body.String())
	}

	// 4. POST login.live.com/oauth20_authorize.srf with OpenPak credentials redirects with code + state.
	q := u.Query()
	form := url.Values{
		"client_id":             {q.Get("client_id")},
		"redirect_uri":          {q.Get("redirect_uri")},
		"state":                 {q.Get("state")},
		"scope":                 {q.Get("scope")},
		"code_challenge":        {q.Get("code_challenge")},
		"code_challenge_method": {q.Get("code_challenge_method")},
		"email":                 {"alice@example.test"},
		"password":              {"pw"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "https://login.live.com/oauth20_authorize.srf", strings.NewReader(form.Encode()))
	postReq.Host = "login.live.com"
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	e.app.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusFound {
		t.Fatalf("POST /oauth20_authorize.srf: %d %s", postRec.Code, postRec.Body.String())
	}
	loc, err := url.Parse(postRec.Header().Get("Location"))
	if err != nil || loc.Query().Get("code") == "" || loc.Query().Get("state") != "state-xyz" {
		t.Fatalf("unexpected redirect location: %q", postRec.Header().Get("Location"))
	}
	code := loc.Query().Get("code")

	// 5. POST /oauth20_token.srf with valid PKCE verifier returns MSA tokens.
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {"000000004027a245"},
		"redirect_uri":  {"https://login.live.com/oauth20_desktop.srf"},
		"code":          {code},
		"code_verifier": {verifier},
	}
	tokReq := httptest.NewRequest(http.MethodPost, "https://login.live.com/oauth20_token.srf", strings.NewReader(tokForm.Encode()))
	tokReq.Host = "login.live.com"
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := httptest.NewRecorder()
	e.app.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("POST /oauth20_token.srf: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp map[string]any
	if err := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	accessTok := tokResp["access_token"].(string)

	// 6. POST sisu.xboxlive.com/authorize completes the chain for Grounded.
	st, sisu := e.jsonDo("POST", "sisu.xboxlive.com", "/authorize", map[string]any{
		"AccessToken":  "d=" + accessTok,
		"AppId":        "000000004027a245",
		"DeviceToken":  devTok,
		"Sandbox":      "RETAIL",
		"SessionId":    rec.Header().Get("X-SessionId"),
		"RelyingParty": "http://xboxlive.com",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("sisu /authorize: %d %v", st, sisu)
	}
	tt := sisu["TitleToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xti"].(map[string]any)
	if tt["tid"] != "2105342780" {
		t.Fatalf("expected Grounded tid 2105342780, got %v", tt["tid"])
	}
}

func TestSISUAuthorizePreservesAuthenticateTitleId(t *testing.T) {
	e := newEnv(t)

	// 1. Device token.
	st, dev := e.jsonDo("POST", "device.auth.xboxlive.com", "/device/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "ProofOfPossession", "Id": "{dev-mcd1}", "DeviceType": "Nintendo"},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("device auth: %d %v", st, dev)
	}
	devTok := dev["Token"].(string)

	// 2. SISU /authenticate for an unmapped AppId carrying explicit TitleId.
	body, _ := json.Marshal(map[string]any{
		"AppId":       "00000000deadbeef",
		"DeviceToken": devTok,
		"Offers":      []string{"service::user.auth.xboxlive.com::MBI_SSL"},
		"RedirectUri": "https://login.live.com/oauth20_desktop.srf",
		"Sandbox":     "RETAIL",
		"TitleId":     "1739375565",
		"TokenType":   "code",
	})
	req := httptest.NewRequest(http.MethodPost, "https://sisu.xboxlive.com/authenticate", bytes.NewReader(body))
	req.Host = "sisu.xboxlive.com"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sisu /authenticate: %d %s", rec.Code, rec.Body.String())
	}
	sid := rec.Header().Get("X-SessionId")
	if sid == "" {
		t.Fatalf("expected X-SessionId")
	}

	// 3. Device-code MSA grant.
	form := url.Values{"client_id": {"00000000deadbeef"}, "scope": {"service::user.auth.xboxlive.com::MBI_SSL"}, "response_type": {"device_code"}}
	st, b := e.do("POST", "login.live.com", "/oauth20_connect.srf", "application/x-www-form-urlencoded", []byte(form.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("connect: %d %s", st, b)
	}
	var dc map[string]any
	_ = json.Unmarshal(b, &dc)
	approve := url.Values{"code": {dc["user_code"].(string)}, "email": {"alice@openpak.org"}, "password": {"pw"}}
	st, _ = e.do("POST", "openpak.org", "/link", "application/x-www-form-urlencoded", []byte(approve.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("approve: %d", st)
	}
	poll := url.Values{"client_id": {"00000000deadbeef"}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dc["device_code"].(string)}}
	st, b = e.do("POST", "login.live.com", "/oauth20_token.srf", "application/x-www-form-urlencoded", []byte(poll.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("token: %d %s", st, b)
	}
	var tk map[string]any
	_ = json.Unmarshal(b, &tk)

	// 4. SISU /authorize with that SessionId echoes TitleId 1739375565.
	st, sisu := e.jsonDo("POST", "sisu.xboxlive.com", "/authorize", map[string]any{
		"AccessToken":  "t=" + tk["access_token"].(string),
		"AppId":        "00000000deadbeef",
		"DeviceToken":  devTok,
		"Sandbox":      "RETAIL",
		"SessionId":    sid,
		"RelyingParty": "http://xboxlive.com",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("sisu /authorize: %d %v", st, sisu)
	}
	tt := sisu["TitleToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xti"].(map[string]any)
	if tt["tid"] != "1739375565" {
		t.Fatalf("expected session tid 1739375565, got %v", tt["tid"])
	}
}
