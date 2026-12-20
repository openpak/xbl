package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestMinecraftDungeons2XBLSupport(t *testing.T) {
	e := newEnv(t)
	e.app.Auth.Titles["00000000497C1B94"] = "1805509784"

	// 1. NSAL includes vex.minecraftservices.com and vex-staging.minecraftservices.com.
	st, nsal := e.jsonDo("GET", "title.mgt.xboxlive.com", "/titles/1805509784/endpoints", nil, nil)
	if st != http.StatusOK {
		t.Fatalf("nsal status=%d body=%v", st, nsal)
	}
	raw, _ := json.Marshal(nsal)
	for _, want := range []string{
		"vex.minecraftservices.com",
		"vex-staging.minecraftservices.com",
		"api.minecraftservices.com",
		"*.playfabapi.com",
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("NSAL missing %q", want)
		}
	}

	// 2. Device + MSA + SISU authorize yields Minecraft Dungeons II titleId 1805509784 (0x6B9DE498).
	st, dev := e.jsonDo("POST", "device.auth.xboxlive.com", "/device/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "ProofOfPossession", "Id": "{dev-mcd2}", "DeviceType": "Nintendo"},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("device auth: %d", st)
	}
	devTok := dev["Token"].(string)

	form := url.Values{"client_id": {"00000000497C1B94"}, "scope": {"service::user.auth.xboxlive.com::MBI_SSL"}, "response_type": {"device_code"}}
	st, b := e.do("POST", "login.live.com", "/oauth20_connect.srf", "application/x-www-form-urlencoded", []byte(form.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("device code: %d %s", st, b)
	}
	var dc map[string]any
	_ = json.Unmarshal(b, &dc)

	approve := url.Values{"code": {dc["user_code"].(string)}, "email": {"alice@openpak.org"}, "password": {"pw"}}
	st, b = e.do("POST", "openpak.org", "/link", "application/x-www-form-urlencoded", []byte(approve.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, b)
	}
	poll := url.Values{"client_id": {"00000000497C1B94"}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dc["device_code"].(string)}}
	st, b = e.do("POST", "login.live.com", "/oauth20_token.srf", "application/x-www-form-urlencoded", []byte(poll.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("token: %d %s", st, b)
	}
	var tok map[string]any
	_ = json.Unmarshal(b, &tok)

	st, sisu := e.jsonDo("POST", "sisu.xboxlive.com", "/authorize", map[string]any{
		"AccessToken":  "t=" + tok["access_token"].(string),
		"AppId":        "00000000497C1B94",
		"DeviceToken":  devTok,
		"Sandbox":      "RETAIL",
		"RelyingParty": "rp://api.minecraftservices.com/",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("sisu authorize: %d %v", st, sisu)
	}
	tt := sisu["TitleToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xti"].(map[string]any)
	if tt["tid"] != "1805509784" {
		t.Fatalf("expected Minecraft Dungeons II tid 1805509784, got %v", tt["tid"])
	}
}
