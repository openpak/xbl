package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestMinecraftBedrockXBLSupport(t *testing.T) {
	e := newEnv(t)
	e.app.Auth.Titles["00000000441CC96B"] = "2047319603"

	// 1. NSAL includes minecraft-services.net, realms, minecraft.net, and b980a380.minecraft.playfabapi.com.
	st, nsal := e.jsonDo("GET", "title.mgt.xboxlive.com", "/titles/2047319603/endpoints", nil, nil)
	if st != http.StatusOK {
		t.Fatalf("nsal status=%d body=%v", st, nsal)
	}
	raw, _ := json.Marshal(nsal)
	for _, want := range []string{
		"*.minecraft-services.net",
		"*.realms.minecraft-services.net",
		"*.minecraft.net",
		"b980a380.minecraft.playfabapi.com",
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("NSAL missing %q", want)
		}
	}

	// 2. Device + MSA + SISU authorize yields Bedrock titleId 2047319603.
	st, dev := e.jsonDo("POST", "device.auth.xboxlive.com", "/device/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "ProofOfPossession", "Id": "{dev-mc}", "DeviceType": "Nintendo"},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("device auth: %d", st)
	}
	devTok := dev["Token"].(string)

	form := url.Values{"client_id": {"00000000441cc96b"}, "scope": {"service::user.auth.xboxlive.com::MBI_SSL"}, "response_type": {"device_code"}}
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
	poll := url.Values{"client_id": {"00000000441cc96b"}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dc["device_code"].(string)}}
	st, b = e.do("POST", "login.live.com", "/oauth20_token.srf", "application/x-www-form-urlencoded", []byte(poll.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("token: %d %s", st, b)
	}
	var tok map[string]any
	_ = json.Unmarshal(b, &tok)

	st, sisu := e.jsonDo("POST", "sisu.xboxlive.com", "/authorize", map[string]any{
		"AccessToken":  "t=" + tok["access_token"].(string),
		"AppId":        "00000000441cc96b",
		"DeviceToken":  devTok,
		"Sandbox":      "RETAIL",
		"RelyingParty": "http://xboxlive.com",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("sisu authorize: %d %v", st, sisu)
	}
	tt := sisu["TitleToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xti"].(map[string]any)
	if tt["tid"] != "2047319603" {
		t.Fatalf("expected Bedrock tid 2047319603, got %v", tt["tid"])
	}
	authTok := sisu["AuthorizationToken"].(map[string]any)["Token"].(string)
	uhs := sisu["AuthorizationToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xui"].([]any)[0].(map[string]any)["uhs"].(string)
	hdr := map[string]string{"Authorization": "XBL3.0 x=" + uhs + ";" + authTok}

	// 3. MPSD session created by Bedrock defaults to 40 maxMembersCount.
	st, sess := e.jsonDo("PUT", "sessiondirectory.xboxlive.com", "/serviceconfigs/00000000-0000-0000-0000-00007a079e33/sessiontemplates/MinecraftLobby/sessions/mc-world-1", map[string]any{
		"members": map[string]any{"me": map[string]any{"constants": map[string]any{"system": map[string]any{"xuid": "2533274790395905"}}}},
	}, hdr)
	if st != http.StatusCreated && st != http.StatusOK {
		t.Fatalf("mpsd put: %d %v", st, sess)
	}
	maxM := sess["constants"].(map[string]any)["system"].(map[string]any)["maxMembersCount"].(float64)
	if int(maxM) != 40 {
		t.Fatalf("expected Bedrock MPSD maxMembersCount=40, got %v", maxM)
	}

	// 4. Club/media/reputation/mobile telemetry endpoints answer 200.
	for _, tc := range []struct {
		method, host, path string
	}{
		{"GET", "clubhub.xboxlive.com", "/clubs/owned"},
		{"GET", "mediahub.xboxlive.com", "/screenshots/search"},
		{"GET", "reputation.xboxlive.com", "/users/me/reputation"},
		{"POST", "mobile.events.data.microsoft.com", "/OneCollector/1.0/"},
	} {
		code, _ := e.jsonDo(tc.method, tc.host, tc.path, nil, hdr)
		if code != http.StatusOK && code != http.StatusNoContent {
			t.Fatalf("%s %s%s -> %d", tc.method, tc.host, tc.path, code)
		}
	}
}
