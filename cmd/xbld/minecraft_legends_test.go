package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestMinecraftLegendsXBLSupport(t *testing.T) {
	e := newEnv(t)
	e.app.Auth.Titles["00000000445D26CC"] = "1639060910"

	// 1. NSAL covers minecraft-services.net and *.playfabapi.com.
	st, nsal := e.jsonDo("GET", "title.mgt.xboxlive.com", "/titles/1639060910/endpoints", nil, nil)
	if st != http.StatusOK {
		t.Fatalf("nsal status=%d body=%v", st, nsal)
	}
	raw, _ := json.Marshal(nsal)
	for _, want := range []string{"*.minecraft-services.net", "*.playfabapi.com"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("NSAL missing %q", want)
		}
	}

	// 2. Device + MSA + SISU authorize yields Minecraft Legends titleId 1639060910 (0x61B215AE).
	st, dev := e.jsonDo("POST", "device.auth.xboxlive.com", "/device/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "ProofOfPossession", "Id": "{dev-mcl}", "DeviceType": "Nintendo"},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("device auth: %d", st)
	}
	devTok := dev["Token"].(string)

	form := url.Values{"client_id": {"00000000445d26cc"}, "scope": {"service::user.auth.xboxlive.com::MBI_SSL"}, "response_type": {"device_code"}}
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
	poll := url.Values{"client_id": {"00000000445d26cc"}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dc["device_code"].(string)}}
	st, b = e.do("POST", "login.live.com", "/oauth20_token.srf", "application/x-www-form-urlencoded", []byte(poll.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("token: %d %s", st, b)
	}
	var tok map[string]any
	_ = json.Unmarshal(b, &tok)

	st, sisu := e.jsonDo("POST", "sisu.xboxlive.com", "/authorize", map[string]any{
		"AccessToken":  "t=" + tok["access_token"].(string),
		"AppId":        "00000000445d26cc",
		"DeviceToken":  devTok,
		"Sandbox":      "RETAIL",
		"RelyingParty": "http://xboxlive.com",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("sisu authorize: %d %v", st, sisu)
	}
	tt := sisu["TitleToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xti"].(map[string]any)
	if tt["tid"] != "1639060910" {
		t.Fatalf("expected Minecraft Legends tid 1639060910, got %v", tt["tid"])
	}
	authTok := sisu["AuthorizationToken"].(map[string]any)["Token"].(string)
	uhs := sisu["AuthorizationToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xui"].([]any)[0].(map[string]any)["uhs"].(string)
	hdr := map[string]string{"Authorization": "XBL3.0 x=" + uhs + ";" + authTok}

	// 3. MPSD session created by Minecraft Legends defaults to 8 maxMembersCount (4v4 PvP / 4p co-op).
	st, sess := e.jsonDo("PUT", "sessiondirectory.xboxlive.com", "/serviceconfigs/00000000-0000-0000-0000-000061b215ae/sessiontemplates/MinecraftLobby/sessions/mcl-world-1", map[string]any{
		"members": map[string]any{"me": map[string]any{"constants": map[string]any{"system": map[string]any{"xuid": "2533274790395905"}}}},
	}, hdr)
	if st != http.StatusCreated && st != http.StatusOK {
		t.Fatalf("mpsd put: %d %v", st, sess)
	}
	maxM := sess["constants"].(map[string]any)["system"].(map[string]any)["maxMembersCount"].(float64)
	if int(maxM) != 8 {
		t.Fatalf("expected Minecraft Legends MPSD maxMembersCount=8, got %v", maxM)
	}
}
