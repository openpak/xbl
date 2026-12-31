// SPDX-License-Identifier: AGPL-3.0-only

package xauth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openpak/xbl/internal/ident"
	"github.com/openpak/xbl/internal/token"
)

type stubDir struct{}

func (stubDir) ByAccount(_ context.Context, account string) (*ident.User, error) {
	return &ident.User{AccountID: account, XUID: ident.XUIDFor(account), Gamertag: "alice"}, nil
}

func TestBedrockXASAndXSTSTitleIDPropagation(t *testing.T) {
	signer := token.NewSigner(bytes.Repeat([]byte{9}, 32))
	svc := &Service{
		Tokens:       signer,
		Dir:          stubDir{},
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Titles:       map[string]string{"000000004426B87D": "1739375565", "00000000441CC96B": "2047319603"},
		DefaultTitle: "1739375565",
	}

	call := func(host, path string, body map[string]any) (int, map[string]any) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "https://"+host+path, bytes.NewReader(raw))
		req.Host = host
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// Device token.
	st, dev := call("device.auth.xboxlive.com", "/device/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "ProofOfPossession", "Id": "{dev-1}", "DeviceType": "Nintendo"},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	})
	if st != http.StatusOK {
		t.Fatalf("device auth: %d %v", st, dev)
	}
	devTok := dev["Token"].(string)

	// MSA token minted for Minecraft Bedrock client_id (00000000441cc96b).
	msaTok := signer.Mint(token.Claims{
		Kind:     token.MSAAccess,
		Account:  "acct-alice",
		ClientID: "00000000441cc96b",
		Scope:    "service::user.auth.xboxlive.com::MBI_SSL",
	}, time.Hour)

	// 1. /title/authenticate with RpsTicket resolves Bedrock tid 2047319603.
	st, tit := call("title.auth.xboxlive.com", "/title/authenticate", map[string]any{
		"Properties": map[string]any{
			"AuthMethod":  "RPS",
			"DeviceToken": devTok,
			"RpsTicket":   "t=" + msaTok,
			"SiteName":    "user.auth.xboxlive.com",
		},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	})
	if st != http.StatusOK {
		t.Fatalf("title auth (RPS): %d %v", st, tit)
	}
	if got := tit["DisplayClaims"].(map[string]any)["xti"].(map[string]any)["tid"]; got != "2047319603" {
		t.Fatalf("title auth (RPS) tid = %v, want 2047319603", got)
	}

	// 2. /title/authenticate with client-attested numeric TitleId resolves 2047319603.
	st, titNum := call("title.auth.xboxlive.com", "/title/authenticate", map[string]any{
		"Properties": map[string]any{
			"DeviceToken": devTok,
			"TitleId":     2047319603,
		},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	})
	if st != http.StatusOK {
		t.Fatalf("title auth (numeric TitleId): %d %v", st, titNum)
	}
	if got := titNum["DisplayClaims"].(map[string]any)["xti"].(map[string]any)["tid"]; got != "2047319603" {
		t.Fatalf("title auth (numeric TitleId) tid = %v, want 2047319603", got)
	}

	// 3. /user/authenticate preserves Bedrock title on UserToken so title-less /xsts/authorize returns 2047319603.
	st, usr := call("user.auth.xboxlive.com", "/user/authenticate", map[string]any{
		"Properties": map[string]any{
			"AuthMethod": "RPS",
			"RpsTicket":  "t=" + msaTok,
			"SiteName":   "user.auth.xboxlive.com",
		},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	})
	if st != http.StatusOK {
		t.Fatalf("user auth: %d %v", st, usr)
	}
	st, xsts := call("xsts.auth.xboxlive.com", "/xsts/authorize", map[string]any{
		"RelyingParty": "https://b980a380.minecraft.playfabapi.com/",
		"TokenType":    "JWT",
		"Properties": map[string]any{
			"DeviceToken": devTok,
			"UserTokens":  []string{usr["Token"].(string)},
			"SandboxId":   "RETAIL",
		},
	})
	if st != http.StatusOK {
		t.Fatalf("xsts (no TitleToken): %d %v", st, xsts)
	}
	if got := xsts["DisplayClaims"].(map[string]any)["xti"].(map[string]any)["tid"]; got != "2047319603" {
		t.Fatalf("xsts (no TitleToken) tid = %v, want 2047319603", got)
	}

	// 4. SISU /authorize without AppId still resolves Bedrock tid from MSA ClientID.
	st, sisu := call("sisu.xboxlive.com", "/authorize", map[string]any{
		"AccessToken":  "t=" + msaTok,
		"DeviceToken":  devTok,
		"Sandbox":      "RETAIL",
		"RelyingParty": "http://xboxlive.com",
	})
	if st != http.StatusOK {
		t.Fatalf("sisu: %d %v", st, sisu)
	}
	if got := sisu["TitleToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xti"].(map[string]any)["tid"]; got != "2047319603" {
		t.Fatalf("sisu fallback tid = %v, want 2047319603", got)
	}
}
