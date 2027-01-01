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

	// 4. Club/media/reputation/mobile telemetry and accountstroubleshooter profile endpoints answer 200.
	for _, tc := range []struct {
		method, host, path string
	}{
		{"GET", "clubhub.xboxlive.com", "/clubs/owned"},
		{"GET", "mediahub.xboxlive.com", "/screenshots/search"},
		{"GET", "reputation.xboxlive.com", "/users/me/reputation"},
		{"POST", "mobile.events.data.microsoft.com", "/OneCollector/1.0/"},
		{"GET", "accountstroubleshooter.xboxlive.com", "/Users/current/profile"},
	} {
		code, _ := e.jsonDo(tc.method, tc.host, tc.path, nil, hdr)
		if code != http.StatusOK && code != http.StatusNoContent {
			t.Fatalf("%s %s%s -> %d", tc.method, tc.host, tc.path, code)
		}
	}

	// 4b. userstats.xboxlive.com/batch?operation=read echoes requestedusers and requestedscids
	// with empty stats arrays (never returning users: [], which causes Switch Bedrock to OOB-read
	// results[0] past XSAPI's 8-byte result buffer).
	const scidA = "4fc10100-5f7a-4470-899b-280835760c07"
	const scidB = "00000000-0000-0000-0000-00007a079e33"
	st, statsResp := e.jsonDo("POST", "userstats.xboxlive.com", "/batch?operation=read", map[string]any{
		"requestedusers": []string{"2574500013247750"},
		"requestedscids": []map[string]any{
			{"scid": scidA, "requestedstats": []string{"MinutesPlayed", "BlockBrokenTotal"}},
			{"scid": scidB, "requestedstats": []string{"DistanceTravelled"}},
		},
	}, hdr)
	if st != http.StatusOK {
		t.Fatalf("userstats /batch: %d %v", st, statsResp)
	}
	users, ok := statsResp["users"].([]any)
	if !ok || len(users) != 1 {
		t.Fatalf("userstats /batch users=%v, want 1 entry", statsResp["users"])
	}
	u0 := users[0].(map[string]any)
	if u0["xuid"] != "2574500013247750" {
		t.Fatalf("userstats /batch xuid=%v, want 2574500013247750", u0["xuid"])
	}
	scids, ok := u0["scids"].([]any)
	if !ok || len(scids) != 2 {
		t.Fatalf("userstats /batch scids=%v, want 2 entries", u0["scids"])
	}
	if scids[0].(map[string]any)["scid"] != scidA || len(scids[0].(map[string]any)["stats"].([]any)) != 0 {
		t.Fatalf("userstats /batch scids[0]=%v", scids[0])
	}
	if scids[1].(map[string]any)["scid"] != scidB || len(scids[1].(map[string]any)["stats"].([]any)) != 0 {
		t.Fatalf("userstats /batch scids[1]=%v", scids[1])
	}

	// Empty batch body still populates the caller's XUID so users is never empty.
	st, statsFallback := e.jsonDo("POST", "userstats.xboxlive.com", "/batch?operation=read", map[string]any{}, hdr)
	if st != http.StatusOK {
		t.Fatalf("userstats /batch fallback: %d %v", st, statsFallback)
	}
	if fu, ok := statsFallback["users"].([]any); !ok || len(fu) != 1 || fu[0].(map[string]any)["xuid"] == "" {
		t.Fatalf("userstats /batch fallback users=%v, want 1 entry with caller xuid", statsFallback["users"])
	}

	// Single-user GET /users/xuid(...)/scids/{scid}/stats/... also populates users and scids.
	st, statsGet := e.jsonDo("GET", "userstats.xboxlive.com", "/users/me/scids/"+scidA+"/stats/MinutesPlayed", nil, hdr)
	if st != http.StatusOK {
		t.Fatalf("userstats GET: %d %v", st, statsGet)
	}
	gu := statsGet["users"].([]any)
	if len(gu) != 1 || len(gu[0].(map[string]any)["scids"].([]any)) != 1 || gu[0].(map[string]any)["scids"].([]any)[0].(map[string]any)["scid"] != scidA {
		t.Fatalf("userstats GET body=%v", statsGet)
	}

	// 5. XAS /title/authenticate, /user/authenticate, and /xsts/authorize (with or without TitleToken)
	// resolve Bedrock titleId 2047319603 from the MSA token's client_id and client-attested TitleId.
	st, titleAuth := e.jsonDo("POST", "title.auth.xboxlive.com", "/title/authenticate", map[string]any{
		"Properties": map[string]any{
			"AuthMethod":  "RPS",
			"DeviceToken": devTok,
			"RpsTicket":   "t=" + tok["access_token"].(string),
			"SiteName":    "user.auth.xboxlive.com",
		},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("title/authenticate (RPS): %d %v", st, titleAuth)
	}
	if got := titleAuth["DisplayClaims"].(map[string]any)["xti"].(map[string]any)["tid"]; got != "2047319603" {
		t.Fatalf("title/authenticate (RPS) tid=%v, want 2047319603", got)
	}

	st, titleAttest := e.jsonDo("POST", "title.auth.xboxlive.com", "/title/authenticate", map[string]any{
		"Properties": map[string]any{
			"DeviceToken": devTok,
			"TitleId":     "2047319603",
		},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("title/authenticate (TitleId): %d %v", st, titleAttest)
	}
	if got := titleAttest["DisplayClaims"].(map[string]any)["xti"].(map[string]any)["tid"]; got != "2047319603" {
		t.Fatalf("title/authenticate (TitleId) tid=%v, want 2047319603", got)
	}

	st, userAuth := e.jsonDo("POST", "user.auth.xboxlive.com", "/user/authenticate", map[string]any{
		"Properties": map[string]any{
			"AuthMethod": "RPS",
			"RpsTicket":  "t=" + tok["access_token"].(string),
			"SiteName":   "user.auth.xboxlive.com",
		},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("user/authenticate: %d %v", st, userAuth)
	}
	st, xstsDU := e.jsonDo("POST", "xsts.auth.xboxlive.com", "/xsts/authorize", map[string]any{
		"RelyingParty": "https://b980a380.minecraft.playfabapi.com/",
		"TokenType":    "JWT",
		"Properties": map[string]any{
			"DeviceToken": devTok,
			"UserTokens":  []string{userAuth["Token"].(string)},
			"SandboxId":   "RETAIL",
		},
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("xsts/authorize (DU): %d %v", st, xstsDU)
	}
	if got := xstsDU["DisplayClaims"].(map[string]any)["xti"].(map[string]any)["tid"]; got != "2047319603" {
		t.Fatalf("xsts/authorize (DU) tid=%v, want 2047319603", got)
	}
}

func TestMergeTitlesPreservesDefaults(t *testing.T) {
	got := mergeTitles("000000004426B87D=1739375565,00000000CAFEBABE=123456789")
	if got["00000000441CC96B"] != "2047319603" {
		t.Fatalf("mergeTitles dropped Bedrock default: %v", got)
	}
	if got["00000000CAFEBABE"] != "123456789" {
		t.Fatalf("mergeTitles missing extra override: %v", got)
	}
}
