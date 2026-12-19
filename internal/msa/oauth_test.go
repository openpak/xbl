package msa

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/openpak/xbl/internal/core"
	"github.com/openpak/xbl/internal/token"
)

type fakeCore struct{}

func (fakeCore) VerifyPassword(_ context.Context, email, password string) (*core.Verified, error) {
	if email == "alice@example.test" && password == "pw" {
		return &core.Verified{AccountID: "acct-alice", Status: core.StatusActive}, nil
	}
	return nil, &core.Error{Code: core.CodeUnauthenticated}
}

func (fakeCore) VerifySecondFactor(_ context.Context, _, _ string) error { return nil }

func (fakeCore) GetAccount(_ context.Context, account string) (*core.Account, error) {
	return &core.Account{Handle: "alice"}, nil
}

func TestOAuthAuthorizeAndPKCEExchange(t *testing.T) {
	signer := token.NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	svc := New(fakeCore{}, signer, slog.New(slog.NewTextHandler(io.Discard, nil)), "https://openpak.org/link")

	verifier := "pkce-verifier-0123456789abcdef0123456789abcdef"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	// Reject untrusted redirect_uri.
	badReq := httptest.NewRequest(http.MethodGet, "https://login.live.com/oauth20_authorize.srf?redirect_uri=https://evil.example/cb", nil)
	badRec := httptest.NewRecorder()
	svc.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for untrusted redirect_uri, got %d", badRec.Code)
	}

	// Render login form for valid XAL redirect.
	getReq := httptest.NewRequest(http.MethodGet, "https://login.live.com/oauth20_authorize.srf?client_id=000000004027a245&redirect_uri="+url.QueryEscape("https://login.live.com/oauth20_desktop.srf")+"&state=st1&scope=xboxlive.signin+offline_access&code_challenge="+challenge+"&code_challenge_method=S256", nil)
	getRec := httptest.NewRecorder()
	svc.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "Sign in with OpenPak") {
		t.Fatalf("GET /oauth20_authorize.srf: %d", getRec.Code)
	}

	// Submit credentials -> 302 redirect with code & state.
	form := url.Values{
		"client_id":             {"000000004027a245"},
		"redirect_uri":          {"https://login.live.com/oauth20_desktop.srf"},
		"state":                 {"st1"},
		"scope":                 {"xboxlive.signin offline_access"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"email":                 {"alice@example.test"},
		"password":              {"pw"},
	}
	postReq := httptest.NewRequest(http.MethodPost, "https://login.live.com/oauth20_authorize.srf", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	svc.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusFound {
		t.Fatalf("POST /oauth20_authorize.srf: %d %s", postRec.Code, postRec.Body.String())
	}
	loc, err := url.Parse(postRec.Header().Get("Location"))
	if err != nil || loc.Query().Get("state") != "st1" || loc.Query().Get("code") == "" {
		t.Fatalf("bad redirect location: %q", postRec.Header().Get("Location"))
	}
	code := loc.Query().Get("code")

	// Exchange with valid verifier succeeds.
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {"000000004027a245"},
		"redirect_uri":  {"https://login.live.com/oauth20_desktop.srf"},
		"code":          {code},
		"code_verifier": {verifier},
	}
	tokReq := httptest.NewRequest(http.MethodPost, "https://login.live.com/oauth20_token.srf", strings.NewReader(tokForm.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := httptest.NewRecorder()
	svc.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("POST /oauth20_token.srf: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp map[string]any
	if err := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); err != nil {
		t.Fatal(err)
	}
	if tokResp["access_token"] == "" || tokResp["refresh_token"] == "" {
		t.Fatalf("missing tokens: %v", tokResp)
	}
	if _, err := signer.Verify(tokResp["access_token"].(string), token.MSAAccess); err != nil {
		t.Fatalf("verify access token: %v", err)
	}

	// Reusing the single-use code fails.
	tokReq2 := httptest.NewRequest(http.MethodPost, "https://login.live.com/oauth20_token.srf", strings.NewReader(tokForm.Encode()))
	tokReq2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec2 := httptest.NewRecorder()
	svc.ServeHTTP(tokRec2, tokReq2)
	if tokRec2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on code reuse, got %d", tokRec2.Code)
	}
}
