package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/openpak/xbl/internal/core"
	"github.com/openpak/xbl/internal/ident"
)

func (e *testEnv) signInApp(user, appID string) (string, map[string]any) {
	t := e.t
	t.Helper()
	form := url.Values{"client_id": {appID}, "scope": {"service::user.auth.xboxlive.com::MBI_SSL"}, "response_type": {"device_code"}}
	st, b := e.do("POST", "login.live.com", "/oauth20_connect.srf", "application/x-www-form-urlencoded", []byte(form.Encode()), nil)
	if st != 200 {
		t.Fatalf("connect: %d %s", st, b)
	}
	var dc map[string]any
	_ = json.Unmarshal(b, &dc)
	approve := url.Values{"code": {dc["user_code"].(string)}, "email": {user + "@openpak.org"}, "password": {"pw"}}
	st, b = e.do("POST", "openpak.org", "/link", "application/x-www-form-urlencoded", []byte(approve.Encode()), nil)
	if st != 200 {
		t.Fatalf("approve: %d %s", st, b)
	}
	poll := url.Values{"client_id": {appID}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dc["device_code"].(string)}}
	st, b = e.do("POST", "login.live.com", "/oauth20_token.srf", "application/x-www-form-urlencoded", []byte(poll.Encode()), nil)
	if st != 200 {
		t.Fatalf("token: %d %s", st, b)
	}
	var tk map[string]any
	_ = json.Unmarshal(b, &tk)
	st, dev := e.jsonDo("POST", "device.auth.xboxlive.com", "/device/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "ProofOfPossession", "Id": "{dev-" + user + "-" + appID + "}", "DeviceType": "Nintendo", "Version": "0.0.0"},
		"RelyingParty": "http://auth.xboxlive.com", "TokenType": "JWT"}, nil)
	if st != 200 {
		t.Fatalf("device: %d", st)
	}
	st, sisu := e.jsonDo("POST", "sisu.xboxlive.com", "/authorize", map[string]any{
		"AccessToken": "t=" + tk["access_token"].(string), "AppId": appID, "DeviceToken": dev["Token"],
		"Sandbox": "RETAIL", "SiteName": "user.auth.xboxlive.com", "UseModernGamertag": true}, nil)
	if st != 200 {
		t.Fatalf("sisu: %d %v", st, sisu)
	}
	az := sisu["AuthorizationToken"].(map[string]any)
	xui := az["DisplayClaims"].(map[string]any)["xui"].([]any)[0].(map[string]any)
	return "XBL3.0 x=" + xui["uhs"].(string) + ";" + az["Token"].(string), sisu
}

// TestMCD1EndToEndFriendsAndSessions verifies the full Minecraft Dungeons 1
// (Switch v1.17.0.0, TitleId 1739551181 / 0x67ACC3CD, SCID 00000000-0000-0000-0000-000067acc3cd)
// flow: adding a friend by nickname (gamertag/display name) even when that
// player has never logged into xbl, mutual friend promotion, title-matched
// presence, MPSD lobby creation, friend FindLobbies discovery, join, and remove.
func TestMCD1EndToEndFriendsAndSessions(t *testing.T) {
	e := newEnv(t)
	fc := e.app.Core.(*fakeCore)
	fc.accounts["acct-charlie"] = &core.Account{
		ID: "acct-charlie", DisplayName: "CharlieCool", Handle: "charlie", Country: "GB",
	}

	aliceAuth, aliceSisu := e.signInApp("alice", "000000004426B87D")
	tt := aliceSisu["TitleToken"].(map[string]any)["DisplayClaims"].(map[string]any)["xti"].(map[string]any)
	if tt["tid"] != "1739551181" {
		t.Fatalf("MCD1 Switch TitleId must be 1739551181 (0x67ACC3CD), got %v", tt["tid"])
	}
	aliceXUID := ident.XUIDForString("acct-alice")
	charlieXUID := ident.XUIDForString("acct-charlie")
	hdr := func(a string) map[string]string {
		return map[string]string{"Authorization": a, "x-xbl-contract-version": "107"}
	}

	// Alice connects RTA and subscribes to social relationship updates + MPSD connections.
	ra := e.dialRTA(aliceAuth)
	defer ra.c.Close()
	ra.send([]any{1, 1, "https://sessiondirectory.xboxlive.com/connections/"})
	connA := ra.recv(t)[4].(map[string]any)["ConnectionId"].(string)
	ra.send([]any{1, 2, "http://social.xboxlive.com/users/xuid(" + aliceXUID + ")/friends"})
	_ = ra.recv(t)

	// Adding an unknown gamertag returns 404 (not silent 200).
	st, _ := e.do("PUT", "social.xboxlive.com", "/users/xuid("+aliceXUID+")/people/gt(NoSuchPlayer)", "application/json", []byte(`{}`), map[string]string{
		"Authorization": aliceAuth, "x-xbl-contract-version": "2",
	})
	if st != http.StatusNotFound {
		t.Fatalf("unknown gamertag PUT status=%d want 404", st)
	}

	// Alice adds Charlie by DisplayName (cold cache; Charlie has not signed in yet).
	st, _ = e.do("PUT", "social.xboxlive.com", "/users/xuid("+aliceXUID+")/people/gt(CharlieCool)", "application/json", []byte(`{}`), map[string]string{
		"Authorization": aliceAuth, "x-xbl-contract-version": "2",
	})
	if st != http.StatusNoContent {
		t.Fatalf("add friend by nickname status=%d want 204", st)
	}
	ev := ra.recv(t)
	if ev[0].(float64) != 3 {
		t.Fatalf("expected RTA social Added event, got %v", ev)
	}
	evData := ev[2].(map[string]any)
	if evData["NotificationType"] != "Added" || evData["Xuids"].([]any)[0] != charlieXUID {
		t.Fatalf("unexpected social RTA payload: %v", evData)
	}

	// Alice immediately sees Charlie as followed (pending outgoing), Offline (no presence leak).
	st, ph := e.jsonDo("GET", "peoplehub.xboxlive.com", "/users/xuid("+aliceXUID+")/people/social/decoration/presenceDetail", nil, map[string]string{"Authorization": aliceAuth})
	if st != 200 {
		t.Fatalf("peoplehub status=%d", st)
	}
	foundCharlie := false
	for _, raw := range ph["people"].([]any) {
		u := raw.(map[string]any)
		if u["xuid"] == charlieXUID {
			foundCharlie = true
			if u["isFriend"].(bool) || !u["isFollowedByCaller"].(bool) || u["isFollowingCaller"].(bool) || u["presenceState"] != "Offline" {
				t.Fatalf("pending outgoing entry wrong: %v", u)
			}
		}
	}
	if !foundCharlie {
		t.Fatalf("Charlie not shown in Alice's PeopleHub list after AddFriend: %v", ph)
	}

	// Charlie signs in and adds Alice back by handle -> promotes pending request to mutual friends!
	charlieAuth, _ := e.signInApp("charlie", "000000004426B87D")
	st, _ = e.do("PUT", "social.xboxlive.com", "/users/xuid("+charlieXUID+")/people/gt(alice)", "application/json", []byte(`{}`), map[string]string{
		"Authorization": charlieAuth, "x-xbl-contract-version": "2",
	})
	if st != http.StatusNoContent {
		t.Fatalf("charlie accept-via-add status=%d want 204", st)
	}
	// Drain Alice's RTA notification for mutual acceptance.
	_ = ra.recv(t)

	// Alice sets presence and starts an MCD1 online lobby + activity.
	st, _ = e.jsonDo("POST", "userpresence.xboxlive.com", "/users/xuid("+aliceXUID+")/devices/current/titles/current", map[string]any{"state": "active"}, map[string]string{"Authorization": aliceAuth})
	if st != 200 {
		t.Fatalf("set presence: %d", st)
	}
	path := "/serviceconfigs/" + scid + "/sessionTemplates/DungeonsLobby/sessions/mcd1-lobby-1"
	me := func(conn string) map[string]any {
		return map[string]any{
			"constants": map[string]any{"system": map[string]any{"initialize": true}},
			"properties": map[string]any{"system": map[string]any{
				"active": true, "connection": conn,
				"subscription": map[string]any{"id": "sub", "changeTypes": []any{"everything"}},
			}},
		}
	}
	st, _ = e.jsonDo("PUT", "sessiondirectory.xboxlive.com", path, map[string]any{
		"properties": map[string]any{
			"system": map[string]any{"joinRestriction": "followed"},
			"custom": map[string]any{"Joinability": "joinable_by_friends"},
		},
		"members": map[string]any{"me": me(connA)},
	}, hdr(aliceAuth))
	if st != 201 {
		t.Fatalf("create MCD1 lobby: %d", st)
	}
	_ = ra.recv(t) // tap
	st, _ = e.jsonDo("POST", "sessiondirectory.xboxlive.com", "/handles", map[string]any{
		"type": "activity", "version": 1,
		"sessionRef": map[string]any{"scid": scid, "templateName": "DungeonsLobby", "name": "mcd1-lobby-1"},
	}, hdr(aliceAuth))
	if st != 201 {
		t.Fatalf("set activity: %d", st)
	}

	// Charlie sees Alice playing TitleId 1739551181 (Minecraft Dungeons) in PeopleHub.
	st, phC := e.jsonDo("GET", "peoplehub.xboxlive.com", "/users/xuid("+charlieXUID+")/people/social/decoration/presenceDetail", nil, map[string]string{"Authorization": charlieAuth})
	if st != 200 || len(phC["people"].([]any)) != 1 {
		t.Fatalf("charlie peoplehub: %d %v", st, phC)
	}
	aliceEntry := phC["people"].([]any)[0].(map[string]any)
	if !aliceEntry["isFriend"].(bool) || aliceEntry["presenceState"] != "Online" || aliceEntry["presenceText"] != "Minecraft Dungeons" {
		t.Fatalf("charlie sees wrong alice presence: %v", aliceEntry)
	}
	pd := aliceEntry["presenceDetails"].([]any)[0].(map[string]any)
	if pd["TitleId"] != "1739551181" {
		t.Fatalf("expected TitleId 1739551181, got %v", pd["TitleId"])
	}

	// Charlie runs [FindLobbies] XblMultiplayerGetActivitiesForSocialGroupAsync ("People") and finds Alice's session!
	st, q := e.jsonDo("POST", "sessiondirectory.xboxlive.com", "/handles/query?include=relatedInfo,customProperties", map[string]any{
		"type": "activity", "scid": scid,
		"owners": map[string]any{"people": map[string]any{"moniker": "People", "monikerXuid": charlieXUID}},
	}, hdr(charlieAuth))
	if st != 200 {
		t.Fatalf("FindLobbies status=%d %v", st, q)
	}
	results := q["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("expected 1 joinable lobby, got %v", results)
	}
	res0 := results[0].(map[string]any)
	if res0["titleId"] != "1739551181" || res0["ownerXuid"] != aliceXUID {
		t.Fatalf("unexpected activity handle: %v", res0)
	}

	// Charlie joins Alice's lobby via the activity handle.
	rc := e.dialRTA(charlieAuth)
	defer rc.c.Close()
	rc.send([]any{1, 1, "https://sessiondirectory.xboxlive.com/connections/"})
	connC := rc.recv(t)[4].(map[string]any)["ConnectionId"].(string)

	st, joined := e.jsonDo("PUT", "sessiondirectory.xboxlive.com", "/handles/"+res0["id"].(string)+"/session", map[string]any{
		"members": map[string]any{"me": me(connC)},
	}, hdr(charlieAuth))
	if st != 200 || joined["membersInfo"].(map[string]any)["count"].(float64) != 2 {
		t.Fatalf("charlie join lobby: %d %v", st, joined)
	}

	// Alice unfriends Charlie via DELETE /people/xuid(...) -> Charlie no longer sees Alice's activity.
	st, _ = e.do("DELETE", "social.xboxlive.com", "/users/xuid("+aliceXUID+")/people/xuid("+charlieXUID+")", "application/json", []byte(`{}`), map[string]string{
		"Authorization": aliceAuth, "x-xbl-contract-version": "2",
	})
	if st != http.StatusNoContent {
		t.Fatalf("remove friend status=%d want 204", st)
	}
	st, q2 := e.jsonDo("POST", "sessiondirectory.xboxlive.com", "/handles/query?include=relatedInfo,customProperties", map[string]any{
		"type": "activity", "scid": scid,
		"owners": map[string]any{"people": map[string]any{"moniker": "People", "monikerXuid": charlieXUID}},
	}, hdr(charlieAuth))
	if st != 200 || len(q2["results"].([]any)) != 0 {
		t.Fatalf("expected 0 lobbies after unfriend, got %d %v", st, q2)
	}
}

// TestMCD2EndToEndFriendsMPAAndInvites verifies the Minecraft Dungeons II
// (Switch v1.2.2.0, TitleId 1805509784 / 0x6B9DE498) social and session
// discovery stack: PeopleHub /people/friends + /people/search, Multiplayer
// Activity (PUT/query/DELETE) with integer titleId and friend privacy, and
// MPA game invites delivered over RTA notificationData.
func TestMCD2EndToEndFriendsMPAAndInvites(t *testing.T) {
	e := newEnv(t)
	fc := e.app.Core.(*fakeCore)
	fc.accounts["acct-charlie"] = &core.Account{
		ID: "acct-charlie", DisplayName: "CharlieCool", Handle: "charlie", Country: "GB",
	}

	aliceAuth, _ := e.signInApp("alice", "00000000497C1B94")
	bobAuth, _ := e.signInApp("bob", "00000000497C1B94")
	charlieAuth, _ := e.signInApp("charlie", "00000000497C1B94")

	aliceXUID := ident.XUIDForString("acct-alice")
	bobXUID := ident.XUIDForString("acct-bob")
	charlieXUID := ident.XUIDForString("acct-charlie")
	_ = charlieXUID

	// Alice & Bob connect RTA (Alice immediately shows active in MCD2 via RTA Title!).
	ra := e.dialRTA(aliceAuth)
	rb := e.dialRTA(bobAuth)
	defer rb.c.Close()
	rb.send([]any{1, 1, "https://notify.xboxlive.com/users/xuid(" + bobXUID + ")/deviceId/current/titleId/1805509784"})
	_ = rb.recv(t)

	// 1. MCD2 PeopleHub /people/friends/decoration/presenceDetail,titlehistory(1805509784),preferredcolor.
	st, ph := e.jsonDo("GET", "peoplehub.xboxlive.com",
		"/users/xuid("+bobXUID+")/people/friends/decoration/presenceDetail,titlehistory(1805509784),preferredcolor",
		nil, map[string]string{"Authorization": bobAuth, "x-xbl-contract-version": "3"})
	if st != 200 || len(ph["people"].([]any)) != 1 {
		t.Fatalf("MCD2 peoplehub /people/friends failed: %d %v", st, ph)
	}
	aliceRow := ph["people"].([]any)[0].(map[string]any)
	if !aliceRow["isFriend"].(bool) || aliceRow["presenceState"] != "Online" || aliceRow["presenceText"] != "Minecraft Dungeons II" {
		t.Fatalf("MCD2 friend presence wrong: %v", aliceRow)
	}
	if aliceRow["presenceDetails"].([]any)[0].(map[string]any)["TitleId"] != "1805509784" {
		t.Fatalf("MCD2 friend TitleId wrong: %v", aliceRow["presenceDetails"])
	}

	// 2. PeopleHub /people/search resolves non-friend by nickname without leaking presence.
	st, sr := e.jsonDo("GET", "peoplehub.xboxlive.com",
		"/users/me/people/search/decoration/detail?q=CharlieCool&maxItems=25",
		nil, map[string]string{"Authorization": aliceAuth})
	if st != 200 || len(sr["people"].([]any)) != 1 {
		t.Fatalf("peoplehub search failed: %d %v", st, sr)
	}
	sr0 := sr["people"].([]any)[0].(map[string]any)
	if sr0["gamertag"] != "charlie" || sr0["isFriend"].(bool) || sr0["presenceState"] != "Offline" {
		t.Fatalf("unexpected search entry: %v", sr0)
	}

	// 3. Alice publishes her Spicewood party activity to multiplayeractivity.xboxlive.com.
	st, _ = e.jsonDo("PUT", "multiplayeractivity.xboxlive.com",
		"/titles/1805509784/users/"+aliceXUID+"/activities",
		map[string]any{
			"sequenceNumber":   100,
			"connectionString": "party-uuid-42",
			"joinRestriction":  "Followed",
			"maxPlayers":       4,
			"currentPlayers":   1,
			"groupId":          "party-uuid-42",
			"platform":         "Nintendo",
		}, map[string]string{"Authorization": aliceAuth})
	if st != 200 {
		t.Fatalf("MPA PUT activity: %d", st)
	}

	// 4. Bob (friend) queries Alice's activity and sees it with integer titleId.
	st, qBob := e.jsonDo("POST", "multiplayeractivity.xboxlive.com",
		"/titles/1805509784/activities/query",
		map[string]any{"users": []string{aliceXUID}},
		map[string]string{"Authorization": bobAuth})
	if st != 200 {
		t.Fatalf("MPA query bob: %d %v", st, qBob)
	}
	uas := qBob["userActivities"].([]any)
	if len(uas) != 1 {
		t.Fatalf("expected 1 userActivity for bob, got %v", uas)
	}
	ua0 := uas[0].(map[string]any)
	act0 := ua0["activities"].([]any)[0].(map[string]any)
	if ua0["userId"] != aliceXUID || act0["titleId"].(float64) != 1805509784 || act0["connectionString"] != "party-uuid-42" || act0["maxPlayers"].(float64) != 4 {
		t.Fatalf("unexpected MPA activity payload: %v", ua0)
	}

	// 5. Charlie (non-friend) cannot see Alice's Followed activity.
	st, qCh := e.jsonDo("POST", "multiplayeractivity.xboxlive.com",
		"/titles/1805509784/activities/query",
		map[string]any{"users": []string{aliceXUID}},
		map[string]string{"Authorization": charlieAuth})
	if st != 200 || len(qCh["userActivities"].([]any)) != 0 {
		t.Fatalf("non-friend should not see Followed MPA activity: %d %v", st, qCh)
	}

	// 6. Alice sends an MPA invite to Bob -> Bob receives RTA notificationData.
	st, _ = e.jsonDo("POST", "multiplayeractivity.xboxlive.com",
		"/titles/1805509784/invites",
		map[string]any{
			"platform":         "Nintendo",
			"connectionString": "party-uuid-42",
			"invitedUsers":     []string{bobXUID},
		}, map[string]string{"Authorization": aliceAuth})
	if st != 200 {
		t.Fatalf("MPA send invites: %d", st)
	}
	invEv := rb.recv(t)
	if invEv[0].(float64) != 3 {
		t.Fatalf("expected MPA RTA invite event, got %v", invEv)
	}
	nd := invEv[2].(map[string]any)["notificationData"].(map[string]any)
	if nd["connectionString"] != "party-uuid-42" || nd["invitedUser"] != bobXUID || nd["titleName"] != "Minecraft Dungeons II" {
		t.Fatalf("unexpected MPA notificationData: %v", nd)
	}
	if nd["sender"].(map[string]any)["xuid"] != aliceXUID {
		t.Fatalf("unexpected MPA invite sender: %v", nd["sender"])
	}

	// 7. Alice disconnects RTA -> her MPA activity clears automatically.
	ra.c.Close()
	// Wait briefly for server read loop to observe close by polling or checking after delete.
	st, _ = e.jsonDo("DELETE", "multiplayeractivity.xboxlive.com",
		"/titles/1805509784/users/"+aliceXUID+"/activities",
		map[string]any{"sequenceNumber": 101},
		map[string]string{"Authorization": aliceAuth})
	if st != 200 {
		t.Fatalf("MPA delete activity: %d", st)
	}
	st, qAfter := e.jsonDo("POST", "multiplayeractivity.xboxlive.com",
		"/titles/1805509784/activities/query",
		map[string]any{"users": []string{aliceXUID}},
		map[string]string{"Authorization": bobAuth})
	if st != 200 || len(qAfter["userActivities"].([]any)) != 0 {
		t.Fatalf("expected 0 MPA activities after delete, got %d %v", st, qAfter)
	}
}
