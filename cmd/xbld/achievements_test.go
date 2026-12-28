package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/openpak/xbl/internal/ach"
)

type fakeAchievements struct {
	mu      sync.Mutex
	unlocks map[string]map[string]map[string]ach.Unlocked // account -> title -> achID -> row
	cat     map[string]ach.Catalogue
}

func newFakeAchievements() *fakeAchievements {
	return &fakeAchievements{
		unlocks: map[string]map[string]map[string]ach.Unlocked{},
		cat: map[string]ach.Catalogue{
			"2047319603": {
				Title:     "minecraft",
				TitleName: "Minecraft",
				Items: []ach.CatalogueItem{
					{ID: "1", Name: "Taking Inventory", Description: "Open your inventory.", Points: 10, HasPoints: true, Position: 1},
					{ID: "2", Name: "Getting Wood", Description: "Punch a tree.", Points: 20, HasPoints: true, Position: 2},
					{ID: "3", Name: "Secret Boss", Description: "Hidden feat.", Points: 50, HasPoints: true, Hidden: true, Position: 3},
				},
			},
		},
	}
}

func (f *fakeAchievements) Unlock(_ context.Context, network, title, account string, items []ach.UnlockItem) ([]ach.Unlocked, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unlocks[account] == nil {
		f.unlocks[account] = map[string]map[string]ach.Unlocked{}
	}
	if f.unlocks[account][title] == nil {
		f.unlocks[account][title] = map[string]ach.Unlocked{}
	}
	out := make([]ach.Unlocked, 0, len(items))
	for _, it := range items {
		cur, exists := f.unlocks[account][title][it.AchievementID]
		newly := false
		if !exists {
			cur = ach.Unlocked{AchievementID: it.AchievementID, GroupID: "default", Network: network}
		}
		if it.Progress > cur.Progress {
			cur.Progress = it.Progress
		}
		if it.UnlockedUnix > 0 && cur.UnlockedUnix == 0 {
			cur.UnlockedUnix = it.UnlockedUnix
			cur.Progress = 100
			newly = true
		}
		f.unlocks[account][title][it.AchievementID] = cur
		cur.NewlyUnlocked = newly
		out = append(out, cur)
	}
	return out, nil
}

func (f *fakeAchievements) ListUnlocks(_ context.Context, _, title, account string, includeProgress bool) ([]ach.TitleUnlocks, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	byTitle := f.unlocks[account]
	var out []ach.TitleUnlocks
	for tid, rows := range byTitle {
		if title != "" && tid != title {
			continue
		}
		tu := ach.TitleUnlocks{Title: tid, NativeID: tid}
		for _, u := range rows {
			if !includeProgress && u.UnlockedUnix == 0 {
				continue
			}
			tu.Unlocks = append(tu.Unlocks, u)
		}
		out = append(out, tu)
	}
	return out, nil
}

func (f *fakeAchievements) GetCatalogue(_ context.Context, _, title string, includeHidden bool) (ach.Catalogue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cat := f.cat[title]
	cp := ach.Catalogue{Title: cat.Title, TitleName: cat.TitleName}
	for _, it := range cat.Items {
		if it.Hidden && !includeHidden {
			it.Name = ""
			it.Description = ""
		}
		cp.Items = append(cp.Items, it)
	}
	return cp, nil
}

func (f *fakeAchievements) ListTitles(_ context.Context, account, _ string) ([]ach.TitleSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ach.TitleSummary
	for tid, rows := range f.unlocks[account] {
		cat := f.cat[tid]
		ptsByID := map[string]uint32{}
		for _, it := range cat.Items {
			ptsByID[it.ID] = it.Points
		}
		var ts ach.TitleSummary
		ts.Title = tid
		ts.NativeID = tid
		for _, u := range rows {
			if u.UnlockedUnix > 0 {
				ts.Unlocked++
				ts.PointsEarned += ptsByID[u.AchievementID]
			}
		}
		out = append(out, ts)
	}
	return out, nil
}

func signInTitle(t *testing.T, e *testEnv, email, appID string) (map[string]string, string) {
	t.Helper()
	st, dev := e.jsonDo("POST", "device.auth.xboxlive.com", "/device/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "ProofOfPossession", "Id": "{dev-" + email + "}", "DeviceType": "Nintendo"},
		"RelyingParty": "http://auth.xboxlive.com",
		"TokenType":    "JWT",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("device auth: %d", st)
	}
	form := url.Values{"client_id": {appID}, "scope": {"service::user.auth.xboxlive.com::MBI_SSL"}, "response_type": {"device_code"}}
	st, b := e.do("POST", "login.live.com", "/oauth20_connect.srf", "application/x-www-form-urlencoded", []byte(form.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("device code: %d %s", st, b)
	}
	var dc map[string]any
	_ = json.Unmarshal(b, &dc)

	approve := url.Values{"code": {dc["user_code"].(string)}, "email": {email}, "password": {"pw"}}
	st, b = e.do("POST", "openpak.org", "/link", "application/x-www-form-urlencoded", []byte(approve.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("approve: %d %s", st, b)
	}
	poll := url.Values{"client_id": {appID}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dc["device_code"].(string)}}
	st, b = e.do("POST", "login.live.com", "/oauth20_token.srf", "application/x-www-form-urlencoded", []byte(poll.Encode()), nil)
	if st != http.StatusOK {
		t.Fatalf("token: %d %s", st, b)
	}
	var tok map[string]any
	_ = json.Unmarshal(b, &tok)

	st, sisu := e.jsonDo("POST", "sisu.xboxlive.com", "/authorize", map[string]any{
		"AccessToken":  "t=" + tok["access_token"].(string),
		"AppId":        appID,
		"DeviceToken":  dev["Token"].(string),
		"Sandbox":      "RETAIL",
		"RelyingParty": "http://xboxlive.com",
	}, nil)
	if st != http.StatusOK {
		t.Fatalf("sisu: %d %v", st, sisu)
	}
	authTok := sisu["AuthorizationToken"].(map[string]any)["Token"].(string)
	xui := sisu["AuthorizationToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xui"].([]any)[0].(map[string]any)
	return map[string]string{"Authorization": "XBL3.0 x=" + xui["uhs"].(string) + ";" + authTok}, xui["xid"].(string)
}

func TestXboxLiveAchievementsAndGamerscore(t *testing.T) {
	e := newEnv(t)
	fa := newFakeAchievements()
	e.app.Ach = fa
	e.app.People.Ach = fa
	e.app.Auth.Titles["00000000441CC96B"] = "2047319603"

	aliceHdr, aliceXUID := signInTitle(t, e, "alice@openpak.org", "00000000441cc96b")
	bobHdr, _ := signInTitle(t, e, "bob@openpak.org", "00000000441cc96b")

	const scid = "00000000-0000-0000-0000-00007a079e33"

	// 1. Alice unlocks achievement 1 (100%) and progresses achievement 2 (40%).
	st, _ := e.jsonDo("POST", "achievements.xboxlive.com",
		"/users/xuid("+aliceXUID+")/achievements/"+scid+"/update/2047319603",
		map[string]any{
			"action":          "progressUpdate",
			"serviceConfigId": scid,
			"titleId":         2047319603,
			"userId":          aliceXUID,
			"achievements": []any{
				map[string]any{"id": "1", "percentComplete": 100},
				map[string]any{"id": "2", "percentComplete": 40},
			},
		}, aliceHdr)
	if st != http.StatusOK {
		t.Fatalf("update status=%d", st)
	}

	// 2. Bob cannot write to Alice's achievements.
	st, _ = e.jsonDo("POST", "achievements.xboxlive.com",
		"/users/xuid("+aliceXUID+")/achievements/"+scid+"/update/2047319603",
		map[string]any{
			"achievements": []any{map[string]any{"id": "2", "percentComplete": 100}},
		}, bobHdr)
	if st != http.StatusForbidden {
		t.Fatalf("cross-user update must be 403, got %d", st)
	}

	// 3. Alice reads all achievements for Minecraft: #1 Achieved, #2 InProgress (40%), #3 hidden redacted.
	st, res := e.jsonDo("GET", "achievements.xboxlive.com",
		"/users/xuid("+aliceXUID+")/achievements?titleId=2047319603", nil, aliceHdr)
	if st != http.StatusOK {
		t.Fatalf("list status=%d body=%v", st, res)
	}
	list := res["achievements"].([]any)
	if len(list) != 3 {
		t.Fatalf("want 3 achievements, got %d: %v", len(list), list)
	}
	a1 := list[0].(map[string]any)
	a2 := list[1].(map[string]any)
	a3 := list[2].(map[string]any)
	if a1["progressState"] != "Achieved" || a1["name"] != "Taking Inventory" {
		t.Fatalf("a1=%v", a1)
	}
	if a2["progressState"] != "InProgress" {
		t.Fatalf("a2=%v", a2)
	}
	if a3["progressState"] != "NotStarted" || a3["name"] != "" || a3["description"] != "" {
		t.Fatalf("locked secret achievement leaked text: %v", a3)
	}

	// 4. unlockedOnly=true returns only #1.
	st, res = e.jsonDo("GET", "achievements.xboxlive.com",
		"/users/xuid("+aliceXUID+")/achievements?titleId=2047319603&unlockedOnly=true", nil, aliceHdr)
	if st != http.StatusOK || len(res["achievements"].([]any)) != 1 {
		t.Fatalf("unlockedOnly: status=%d res=%v", st, res)
	}

	// 5. Single achievement endpoint returns #1.
	st, res = e.jsonDo("GET", "achievements.xboxlive.com",
		"/users/xuid("+aliceXUID+")/achievements/"+scid+"/1?titleId=2047319603", nil, aliceHdr)
	if st != http.StatusOK || len(res["achievements"].([]any)) != 1 {
		t.Fatalf("single get: status=%d res=%v", st, res)
	}

	// 6. Profile Gamerscore reflects Alice's 10G from achievement #1.
	st, prof := e.jsonDo("GET", "profile.xboxlive.com",
		"/users/xuid("+aliceXUID+")/profile/settings?settings=Gamertag,Gamerscore", nil, aliceHdr)
	if st != http.StatusOK {
		t.Fatalf("profile status=%d", st)
	}
	settings := prof["profileUsers"].([]any)[0].(map[string]any)["settings"].([]any)
	var gs string
	for _, s := range settings {
		m := s.(map[string]any)
		if m["id"] == "Gamerscore" {
			gs = m["value"].(string)
		}
	}
	if gs != "10" {
		t.Fatalf("want Gamerscore 10, got %q", gs)
	}
}

func TestNilAchievementsClientNoPanic(t *testing.T) {
	e := newEnv(t)
	// Assign a typed nil *ach.Client to ensure nil-receiver guards also protect
	// profile, peoplehub, and achievements handlers even if a caller passes one.
	var typedNil *ach.Client
	e.app.Ach = typedNil
	e.app.People.Ach = typedNil

	aliceAuth, _ := e.signIn("alice")
	_, _ = e.signIn("bob")
	hdr := map[string]string{"Authorization": aliceAuth}

	st, prof := e.jsonDo("GET", "profile.xboxlive.com",
		"/users/gt(bob)/profile/settings?settings=Gamertag,Gamerscore", nil, hdr)
	if st != http.StatusOK {
		t.Fatalf("profile gt(bob) status=%d %v", st, prof)
	}
	st, ph := e.jsonDo("GET", "peoplehub.xboxlive.com",
		"/users/me/people/social/decoration/presenceDetail", nil, hdr)
	if st != http.StatusOK || len(ph["people"].([]any)) != 1 {
		t.Fatalf("peoplehub status=%d %v", st, ph)
	}
	if ph["people"].([]any)[0].(map[string]any)["gamerScore"] != "0" {
		t.Fatalf("expected gamerScore 0, got %v", ph)
	}
	st, achList := e.jsonDo("GET", "achievements.xboxlive.com",
		"/users/me/achievements?titleId=1739375565", nil, hdr)
	if st != http.StatusOK {
		t.Fatalf("achievements list status=%d %v", st, achList)
	}
	st, _ = e.jsonDo("POST", "achievements.xboxlive.com",
		"/users/me/achievements/00000000-0000-0000-0000-000067acc3cd/update/1739375565",
		map[string]any{"achievements": []map[string]any{{"id": "1", "percentComplete": 100}}}, hdr)
	if st != http.StatusOK {
		t.Fatalf("achievements update status=%d", st)
	}
}
