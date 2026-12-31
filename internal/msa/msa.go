// Package msa answers the Microsoft account endpoints a console's XAL uses at
// login.live.com: the remote-connect (device code) flow and refresh, plus the
// OpenPak page where a person approves a console's code with their OpenPak
// email and password.
//
// Flow (public OAuth 2.0 device authorization, RFC 8628, in MSA's dialect):
//
//	POST /oauth20_connect.srf  client_id, scope, response_type=device_code
//	  -> {user_code, device_code, verification_uri, expires_in, interval}
//	POST /oauth20_token.srf    grant_type=urn:ietf:params:oauth:grant-type:device_code
//	  -> 400 {"error":"authorization_pending"} until approved, then tokens
//	POST /oauth20_token.srf    grant_type=refresh_token, refresh_token, scope
package msa

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/openpak/xbl/internal/core"
	"github.com/openpak/xbl/internal/ident"
	"github.com/openpak/xbl/internal/token"
)

// Lifetimes.
const (
	codeTTL    = 15 * time.Minute
	pollEvery  = 5 // seconds
	accessTTL  = 24 * time.Hour
	refreshTTL = 90 * 24 * time.Hour
)

// Core is the account-core surface the approval page needs.
type Core interface {
	VerifyPassword(ctx context.Context, email, password string) (*core.Verified, error)
	VerifySecondFactor(ctx context.Context, accountID, code string) error
	GetAccount(ctx context.Context, account string) (*core.Account, error)
}

// Service is the login.live.com handler.
type Service struct {
	Core    Core
	Tokens  *token.Signer
	Log     *slog.Logger
	LinkURL string // shown to the console as verification_uri
	// LinkRedirect, when set, turns the public /link page into a redirect to
	// it (the website's page), carrying the code as ?code=.
	LinkRedirect string

	mu        sync.Mutex
	pending   map[string]*grant    // device_code -> grant
	byUser    map[string]string    // user_code -> device_code
	ended     map[string]endMark   // user_code -> why it stopped (kept endedTTL)
	authCodes map[string]*authCode // OAuth2 authorization_code -> authCode
}

type authCode struct {
	clientID, redirectURI, scope string
	codeChallenge, method        string
	account                      string
	exp                          time.Time
}

// endMark remembers why a user code stopped being valid, so the approval page
// can say "expired" or "already used" instead of "unknown".
type endMark struct {
	reason string // ReasonExpired or ReasonUsed
	at     time.Time
}

// Why a code is not pending (the "reason" field of the internal API's 404).
const (
	ReasonUnknown = "unknown"
	ReasonExpired = "expired"
	ReasonUsed    = "used"
)

const endedTTL = time.Hour

type grant struct {
	userCode, clientID, scope string
	exp                       time.Time
	account                   string
}

// New builds the service.
func New(c Core, t *token.Signer, log *slog.Logger, linkURL string) *Service {
	return &Service{
		Core:      c,
		Tokens:    t,
		Log:       log,
		LinkURL:   linkURL,
		pending:   map[string]*grant{},
		byUser:    map[string]string{},
		ended:     map[string]endMark{},
		authCodes: map[string]*authCode{},
	}
}

// ServeHTTP routes by path.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch strings.ToLower(r.URL.Path) {
	case "/oauth20_authorize.srf":
		s.authorize(w, r)
	case "/oauth20_connect.srf":
		s.connect(w, r)
	case "/oauth20_token.srf":
		s.token(w, r)
	case "/oauth20_logout.srf", "/oauth20_desktop.srf":
		w.WriteHeader(http.StatusOK)
	case "/link", "/link/", "/xbox/link", "/xbox/link/":
		s.link(w, r)
	default:
		http.NotFound(w, r)
	}
}

const codeAlphabet = "BCDFGHJKLMNPQRSTVWXZ23456789" // no vowels, no 0/1: no words, no lookalikes

func randomString(alphabet string, n int) string {
	b := make([]byte, n)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func (s *Service) connect(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "bad form")
		return
	}
	if r.Form.Get("response_type") != "device_code" {
		oauthError(w, http.StatusBadRequest, "unsupported_response_type", "only device_code is supported")
		return
	}
	g := &grant{clientID: r.Form.Get("client_id"), scope: r.Form.Get("scope"), exp: time.Now().Add(codeTTL)}
	device := randomString("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789", 40)
	s.mu.Lock()
	s.gc()
	for {
		g.userCode = randomString(codeAlphabet, 8)
		if _, taken := s.byUser[g.userCode]; !taken {
			break
		}
	}
	s.pending[device] = g
	s.byUser[g.userCode] = device
	delete(s.ended, g.userCode)
	s.mu.Unlock()
	s.Log.Info("msa device code issued", "client", g.clientID, "scope", g.scope)
	writeJSON(w, http.StatusOK, map[string]any{
		"user_code":        g.userCode,
		"device_code":      device,
		"verification_uri": s.LinkURL,
		"expires_in":       int(codeTTL.Seconds()),
		"interval":         pollEvery,
	})
}

func (s *Service) gc() {
	now := time.Now()
	for d, g := range s.pending {
		if now.After(g.exp) {
			s.end(g, ReasonExpired)
			delete(s.byUser, g.userCode)
			delete(s.pending, d)
		}
	}
	for c, m := range s.ended {
		if now.Sub(m.at) > endedTTL {
			delete(s.ended, c)
		}
	}
	for code, ac := range s.authCodes {
		if now.After(ac.exp) {
			delete(s.authCodes, code)
		}
	}
}

// end records why g stopped (caller holds mu).
func (s *Service) end(g *grant, reason string) {
	if g.account != "" {
		reason = ReasonUsed
	}
	s.ended[g.userCode] = endMark{reason: reason, at: time.Now()}
}

func (s *Service) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "bad form")
		return
	}
	switch gt := r.Form.Get("grant_type"); gt {
	case "urn:ietf:params:oauth:grant-type:device_code", "device_code":
		dc := r.Form.Get("device_code")
		s.mu.Lock()
		g, ok := s.pending[dc]
		if ok && time.Now().After(g.exp) {
			s.end(g, ReasonExpired)
			delete(s.byUser, g.userCode)
			delete(s.pending, dc)
			ok = false
		}
		var acct string
		if ok && g.account != "" {
			acct = g.account
			s.end(g, ReasonUsed)
			delete(s.byUser, g.userCode)
			delete(s.pending, dc)
		}
		s.mu.Unlock()
		switch {
		case !ok:
			oauthError(w, http.StatusBadRequest, "expired_token", "The device code has expired or is unknown.")
		case acct == "":
			oauthError(w, http.StatusBadRequest, "authorization_pending", "The user has not yet approved this code.")
		default:
			cid := g.clientID
			if cid == "" {
				cid = r.Form.Get("client_id")
			}
			s.Log.Info("msa device code redeemed", "client", cid)
			s.issue(w, acct, g.scope, cid)
		}
	case "authorization_code":
		code := r.Form.Get("code")
		s.mu.Lock()
		s.gc()
		ac, ok := s.authCodes[code]
		if ok {
			delete(s.authCodes, code)
		}
		s.mu.Unlock()
		if !ok || time.Now().After(ac.exp) {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The authorization code is invalid or expired.")
			return
		}
		if redir := r.Form.Get("redirect_uri"); redir != "" && ac.redirectURI != "" && redir != ac.redirectURI {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri mismatch.")
			return
		}
		if ac.codeChallenge != "" {
			verifier := r.Form.Get("code_verifier")
			if verifier == "" {
				oauthError(w, http.StatusBadRequest, "invalid_grant", "code_verifier is required.")
				return
			}
			var got string
			switch strings.ToUpper(ac.method) {
			case "", "S256":
				sum := sha256.Sum256([]byte(verifier))
				got = base64.RawURLEncoding.EncodeToString(sum[:])
			case "PLAIN":
				got = verifier
			default:
				oauthError(w, http.StatusBadRequest, "invalid_grant", "unsupported code_challenge_method.")
				return
			}
			if !hmacEqual(got, ac.codeChallenge) {
				oauthError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed.")
				return
			}
		}
		if _, err := s.Core.GetAccount(r.Context(), ac.account); err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The account is not available.")
			return
		}
		scope := r.Form.Get("scope")
		if scope == "" {
			scope = ac.scope
		}
		cid := ac.clientID
		if cid == "" {
			cid = r.Form.Get("client_id")
		}
		s.Log.Info("msa authorization code redeemed", "client", cid)
		s.issue(w, ac.account, scope, cid)
	case "refresh_token":
		c, err := s.Tokens.Verify(r.Form.Get("refresh_token"), token.MSARefresh)
		if err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The refresh token is invalid or expired.")
			return
		}
		if _, err := s.Core.GetAccount(r.Context(), c.Account); err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "The account is not available.")
			return
		}
		scope := r.Form.Get("scope")
		if scope == "" {
			scope = c.Scope
		}
		cid := c.ClientID
		if cid == "" {
			cid = r.Form.Get("client_id")
		}
		s.issue(w, c.Account, scope, cid)
	default:
		s.Log.Warn("msa unsupported grant", "grant_type", gt)
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "unsupported grant_type")
	}
}

func (s *Service) issue(w http.ResponseWriter, account, scope, clientID string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"token_type":    "bearer",
		"expires_in":    int(accessTTL.Seconds()),
		"scope":         scope,
		"access_token":  s.Tokens.Mint(token.Claims{Kind: token.MSAAccess, Account: account, Scope: scope, ClientID: clientID}, accessTTL),
		"refresh_token": s.Tokens.Mint(token.Claims{Kind: token.MSARefresh, Account: account, Scope: scope, ClientID: clientID}, refreshTTL),
		"user_id":       fmt.Sprintf("%016x", ident.XUIDFor(account)),
	})
}

// Approve marks a user code as approved by account (used by the page).
func (s *Service) Approve(userCode, account string) bool {
	_, reason := s.approve(userCode, account)
	return reason == ""
}

// approve is Approve with the reason a code could not be approved.
func (s *Service) approve(userCode, account string) (*grant, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, reason := s.live(userCode)
	if g != nil {
		g.account = account
	}
	return g, reason
}

func normCode(c string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(c)))
}

// live finds a pending, unapproved code, or says why there is none (caller holds mu).
func (s *Service) live(userCode string) (*grant, string) {
	userCode = normCode(userCode)
	if g := s.pending[s.byUser[userCode]]; g != nil {
		switch {
		case g.account != "":
			return nil, ReasonUsed
		case time.Now().After(g.exp):
			return nil, ReasonExpired
		}
		return g, ""
	}
	if m, ok := s.ended[userCode]; ok {
		return nil, m.reason
	}
	return nil, ReasonUnknown
}

// Pending describes a code that is waiting for approval.
type Pending struct {
	UserCode  string    `json:"user_code"`
	ClientID  string    `json:"client_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Lookup reports a pending, unapproved code (normalised as Approve does).
func (s *Service) Lookup(userCode string) (*Pending, bool) {
	p, reason := s.lookup(userCode)
	return p, reason == ""
}

func (s *Service) lookup(userCode string) (*Pending, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, reason := s.live(userCode)
	if g == nil {
		return nil, reason
	}
	return &Pending{UserCode: g.userCode, ClientID: g.clientID, ExpiresAt: g.exp.UTC()}, ""
}

// Internal is the approval API for a trusted front that has already
// signed the person in (the website's /link page). It must only be served
// on a private listener, and every call needs the internal key:
//
//	GET  /internal/v1/link/{user_code}            200 {user_code, client_id, expires_at} | 404
//	POST /internal/v1/link/approve {"user_code","account_id"}
//	                                               200 {"approved":true,"gamertag"} | 404 | 403 | 400
//
// A 404 for a code is {"error":"code_not_found_or_expired","reason":R}, R one
// of unknown, expired, used (the reason is remembered for an hour).
func (s *Service) Internal(key string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key == "" || !hmacEqual(r.Header.Get("X-Internal-Key"), key) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		p := r.URL.Path
		switch {
		case r.Method == http.MethodPost && p == "/internal/v1/link/approve":
			var req struct {
				UserCode  string `json:"user_code"`
				AccountID string `json:"account_id"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.UserCode == "" || req.AccountID == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "user_code and account_id are required"})
				return
			}
			a, err := s.Core.GetAccount(r.Context(), req.AccountID)
			if err != nil {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "account_not_active"})
				return
			}
			if _, reason := s.approve(req.UserCode, req.AccountID); reason != "" {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "code_not_found_or_expired", "reason": reason})
				return
			}
			s.Log.Info("msa device code approved", "via", "internal")
			writeJSON(w, http.StatusOK, map[string]any{"approved": true, "gamertag": ident.Gamertag(a)})
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/internal/v1/link/"):
			pd, reason := s.lookup(strings.TrimPrefix(p, "/internal/v1/link/"))
			if pd == nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "code_not_found_or_expired", "reason": reason})
				return
			}
			writeJSON(w, http.StatusOK, pd)
		default:
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		}
	})
}

func hmacEqual(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

var page = template.Must(template.New("link").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>OpenPak - link a console</title>
<style>body{font-family:system-ui,sans-serif;max-width:28rem;margin:3rem auto;padding:0 1rem;color:#111}
input{display:block;width:100%;box-sizing:border-box;padding:.6rem;margin:.3rem 0 1rem;font-size:1rem}
button{padding:.7rem 1.4rem;font-size:1rem}.msg{padding:.8rem;border-radius:.4rem;background:#eef}.err{background:#fee}</style></head>
<body><h1>Link a console</h1>
{{if .Done}}<p class="msg">Done. Your console is signing in as <b>{{.Gamertag}}</b>. You can close this page.</p>
{{else}}<p>Enter the code your game shows, then sign in with your OpenPak account.</p>
{{if .Error}}<p class="msg err">{{.Error}}</p>{{end}}
<form method="post">
<label>Code<input name="code" value="{{.Code}}" autocomplete="off" autocapitalize="characters" required></label>
<label>OpenPak email<input name="email" type="email" value="{{.Email}}" autocomplete="username" required></label>
<label>Password<input name="password" type="password" autocomplete="current-password" required></label>
{{if .NeedOTP}}<label>Two-factor code<input name="otp" inputmode="numeric" autocomplete="one-time-code" required></label>{{end}}
<button type="submit">Link</button></form>{{end}}
</body></html>`))

type pageData struct {
	Code, Email, Error, Gamertag string
	NeedOTP, Done                bool
}

func (s *Service) link(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'")
	w.Header().Set("X-Frame-Options", "DENY")
	if s.LinkRedirect != "" {
		// The website's page signs the person in with its own session.
		code := r.URL.Query().Get("otc")
		if code == "" {
			code = r.URL.Query().Get("code")
		}
		to := s.LinkRedirect
		if code = normCode(code); code != "" {
			to += "?code=" + url.QueryEscape(code)
		}
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	if r.Method != http.MethodPost {
		page.Execute(w, pageData{Code: r.URL.Query().Get("otc")})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	d := pageData{Code: r.PostForm.Get("code"), Email: r.PostForm.Get("email")}
	v, err := s.Core.VerifyPassword(r.Context(), d.Email, r.PostForm.Get("password"))
	switch {
	case core.IsCode(err, core.CodeUnauthenticated):
		d.Error = "That email and password do not match an OpenPak account."
	case err != nil:
		s.Log.Error("link: verify password", "err", err)
		d.Error = "OpenPak accounts are unavailable right now. Try again in a minute."
	case v.AccountID == "" || v.Status != core.StatusActive:
		d.Error = "This account cannot sign in."
	}
	if d.Error == "" && v.TwoFactorRequired {
		otp := strings.TrimSpace(r.PostForm.Get("otp"))
		if otp == "" {
			d.NeedOTP, d.Error = true, "Enter your two-factor code."
		} else if err := s.Core.VerifySecondFactor(r.Context(), v.AccountID, otp); err != nil {
			d.NeedOTP, d.Error = true, "That two-factor code is not right."
		}
	}
	if d.Error == "" && !s.Approve(d.Code, v.AccountID) {
		d.Error = "That code is not valid any more. Start the sign-in on your console again."
	}
	if d.Error != "" {
		w.WriteHeader(http.StatusOK)
		page.Execute(w, d)
		return
	}
	if a, err := s.Core.GetAccount(r.Context(), v.AccountID); err == nil {
		d.Gamertag = ident.Gamertag(a)
	}
	d.Done = true
	s.Log.Info("msa device code approved")
	page.Execute(w, d)
}

var authPage = template.Must(template.New("authorize").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>OpenPak - Sign in</title>
<style>body{font-family:system-ui,sans-serif;max-width:28rem;margin:2rem auto;padding:0 1rem;color:#111}
input{display:block;width:100%;box-sizing:border-box;padding:.6rem;margin:.3rem 0 1rem;font-size:1rem}
button{padding:.7rem 1.4rem;font-size:1rem}.msg{padding:.8rem;border-radius:.4rem;background:#eef}.err{background:#fee}</style></head>
<body><h1>Sign in with OpenPak</h1>
<p>Sign in with your OpenPak account to enable cross-platform play.</p>
{{if .Error}}<p class="msg err">{{.Error}}</p>{{end}}
<form method="post">
<input type="hidden" name="client_id" value="{{.ClientID}}">
<input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
<input type="hidden" name="state" value="{{.State}}">
<input type="hidden" name="scope" value="{{.Scope}}">
<input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
<input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}">
<label>OpenPak email<input name="email" type="email" value="{{.Email}}" autocomplete="username" required></label>
<label>Password<input name="password" type="password" autocomplete="current-password" required></label>
{{if .NeedOTP}}<label>Two-factor code<input name="otp" inputmode="numeric" autocomplete="one-time-code" required></label>{{end}}
<button type="submit">Sign in</button></form>
</body></html>`))

type authPageData struct {
	ClientID, RedirectURI, State, Scope       string
	CodeChallenge, CodeChallengeMethod        string
	Email, Error                              string
	NeedOTP                                   bool
}

func allowedOAuthRedirect(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if strings.HasPrefix(scheme, "ms-xal-") {
		return true
	}
	if scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "login.live.com" || host == "sisu.xboxlive.com"
}

func (s *Service) authorize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("X-Frame-Options", "DENY")

	if r.Method != http.MethodPost {
		q := r.URL.Query()
		redir := q.Get("redirect_uri")
		if !allowedOAuthRedirect(redir) {
			http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
			return
		}
		authPage.Execute(w, authPageData{
			ClientID:            q.Get("client_id"),
			RedirectURI:         redir,
			State:               q.Get("state"),
			Scope:               q.Get("scope"),
			CodeChallenge:       q.Get("code_challenge"),
			CodeChallengeMethod: q.Get("code_challenge_method"),
		})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	d := authPageData{
		ClientID:            r.PostForm.Get("client_id"),
		RedirectURI:         r.PostForm.Get("redirect_uri"),
		State:               r.PostForm.Get("state"),
		Scope:               r.PostForm.Get("scope"),
		CodeChallenge:       r.PostForm.Get("code_challenge"),
		CodeChallengeMethod: r.PostForm.Get("code_challenge_method"),
		Email:               r.PostForm.Get("email"),
	}
	if !allowedOAuthRedirect(d.RedirectURI) {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	v, err := s.Core.VerifyPassword(r.Context(), d.Email, r.PostForm.Get("password"))
	switch {
	case core.IsCode(err, core.CodeUnauthenticated):
		d.Error = "That email and password do not match an OpenPak account."
	case err != nil:
		s.Log.Error("authorize: verify password", "err", err)
		d.Error = "OpenPak accounts are unavailable right now. Try again in a minute."
	case v.AccountID == "" || v.Status != core.StatusActive:
		d.Error = "This account cannot sign in."
	}
	if d.Error == "" && v.TwoFactorRequired {
		otp := strings.TrimSpace(r.PostForm.Get("otp"))
		if otp == "" {
			d.NeedOTP, d.Error = true, "Enter your two-factor code."
		} else if err := s.Core.VerifySecondFactor(r.Context(), v.AccountID, otp); err != nil {
			d.NeedOTP, d.Error = true, "That two-factor code is not right."
		}
	}
	if d.Error != "" {
		w.WriteHeader(http.StatusOK)
		authPage.Execute(w, d)
		return
	}

	code := randomString("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789", 40)
	scope := d.Scope
	if strings.TrimSpace(scope) == "" {
		scope = "xboxlive.signin offline_access"
	}
	s.mu.Lock()
	s.gc()
	if s.authCodes == nil {
		s.authCodes = map[string]*authCode{}
	}
	s.authCodes[code] = &authCode{
		clientID:      d.ClientID,
		redirectURI:   d.RedirectURI,
		scope:         scope,
		codeChallenge: d.CodeChallenge,
		method:        d.CodeChallengeMethod,
		account:       v.AccountID,
		exp:           time.Now().Add(5 * time.Minute),
	}
	s.mu.Unlock()

	target, err := url.Parse(d.RedirectURI)
	if err != nil {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	rq := target.Query()
	rq.Set("code", code)
	if d.State != "" {
		rq.Set("state", d.State)
	}
	target.RawQuery = rq.Encode()
	s.Log.Info("msa authorization code issued", "client", d.ClientID)
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// Expire ends a code's life now, as if its 15 minutes had passed (tests).
func (s *Service) Expire(userCode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.pending[s.byUser[normCode(userCode)]]; g != nil {
		g.exp = time.Now().Add(-time.Second)
	}
}

// EraseAccount drops the pending device-code grants approved for the account (account erasure).
func (s *Service) EraseAccount(account string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for dc, g := range s.pending {
		if g.account == account {
			delete(s.byUser, g.userCode)
			delete(s.pending, dc)
			n++
		}
	}
	for code, ac := range s.authCodes {
		if ac.account == account {
			delete(s.authCodes, code)
			n++
		}
	}
	return n
}
