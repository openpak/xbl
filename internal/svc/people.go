package svc

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openpak/xbl/internal/core"
	"github.com/openpak/xbl/internal/ident"
	"github.com/openpak/xbl/internal/rta"
)

// Caller is the authenticated user.
type Caller struct {
	Account string
	XUID    uint64
	Title   string
}

// Core is the account-core surface the people services read.
type Core interface {
	ListFriends(ctx context.Context, account string) ([]core.Friend, error)
	GetPresence(ctx context.Context, accounts []string) (map[string]core.Presence, error)
	GetAvatar(ctx context.Context, accountID string, size uint32) ([]byte, error)
}

// SocialCore is the optional friend-graph mutation and pending-request surface
// implemented by core.Client for social.xboxlive.com PUT/DELETE and MPA checks.
type SocialCore interface {
	ListOutgoingRequests(ctx context.Context, account string) ([]core.Friend, error)
	RequestFriend(ctx context.Context, requesterID, addresseeID string) (int, error)
	AcceptFriend(ctx context.Context, addresseeID, requesterID string) (int, error)
	RemoveFriend(ctx context.Context, accountID, otherID string) error
	GetRelationship(ctx context.Context, accountID, otherID string) (int, error)
}

// Directory resolves identities.
type Directory interface {
	ByAccount(ctx context.Context, account string) (*ident.User, error)
	ByXUID(ctx context.Context, xuid uint64) (*ident.User, error)
	ByGamertag(ctx context.Context, tag string) (*ident.User, error)
}

// People serves profile, social, peoplehub, presence, privacy and the
// smaller per-user services. Friends are the account core's; presence is
// what titles report here, else the core's network-wide presence.
type People struct {
	Auth      func(r *http.Request) (*Caller, error)
	Dir       Directory
	Core      Core
	Ach       Achievements
	Hub       *rta.Hub
	Log       *slog.Logger
	TitleName map[string]string // title id -> display name
	ImageHost string            // e.g. https://images-eds.xboxlive.com
	Now       func() time.Time

	mu         sync.Mutex
	presence   map[uint64]*presenceRec
	activities map[mpaKey]*mpaActivity
}

type presenceRec struct {
	Title string
	State string
	Rich  string
	At    time.Time
}

// heartbeat is how often a title re-posts presence; a record older than
// twice this is stale.
const heartbeat = 300

func (p *People) write(w http.ResponseWriter, status int, v any) { WriteJSON(w, status, v) }

var (
	userRe         = regexp.MustCompile(`(?i)^/users/(me|xuid\((\d+)\)|gt\(([^)]*)\))(/.*)?$`)
	socialTargetRe = regexp.MustCompile(`(?i)^/people/(xuid\((\d+)\)|gt\(([^)]*)\))/?$`)
	peopleXUIDsRe  = regexp.MustCompile(`(?i)^/people/xuids\(([^)]*)\)(?:/.*)?$`)
)

// targetRaw resolves the user a /users/... path names and returns both the
// lowercased remainder and the original-case remainder.
func (p *People) targetRaw(ctx context.Context, c *Caller, path string) (*ident.User, string, string, bool) {
	m := userRe.FindStringSubmatch(path)
	if m == nil {
		return nil, "", "", false
	}
	rawRest := m[4]
	rest := strings.ToLower(rawRest)
	switch {
	case strings.EqualFold(m[1], "me"):
		u, err := p.Dir.ByAccount(ctx, c.Account)
		return u, rest, rawRest, err == nil
	case m[2] != "":
		x, _ := strconv.ParseUint(m[2], 10, 64)
		if x == c.XUID {
			u, err := p.Dir.ByAccount(ctx, c.Account)
			return u, rest, rawRest, err == nil
		}
		u, err := p.Dir.ByXUID(ctx, x)
		return u, rest, rawRest, err == nil
	default:
		u, err := p.Dir.ByGamertag(ctx, m[3])
		return u, rest, rawRest, err == nil
	}
}

// target resolves the user a /users/... path names.
func (p *People) target(ctx context.Context, c *Caller, path string) (*ident.User, string, bool) {
	u, rest, _, ok := p.targetRaw(ctx, c, path)
	return u, rest, ok
}

func (p *People) outgoingFriends(ctx context.Context, account string) []*ident.User {
	sw, ok := p.Core.(SocialCore)
	if !ok {
		return nil
	}
	fs, err := sw.ListOutgoingRequests(ctx, account)
	if err != nil {
		return nil
	}
	out := make([]*ident.User, 0, len(fs))
	for _, f := range fs {
		if u, err := p.Dir.ByAccount(ctx, f.AccountID); err == nil {
			out = append(out, u)
		}
	}
	return out
}

func (p *People) friends(ctx context.Context, account string) []*ident.User {
	fs, err := p.Core.ListFriends(ctx, account)
	if err != nil {
		p.Log.Warn("people: friends unavailable", "err", err)
		return nil
	}
	out := make([]*ident.User, 0, len(fs))
	for _, f := range fs {
		if u, err := p.Dir.ByAccount(ctx, f.AccountID); err == nil {
			out = append(out, u)
		}
	}
	return out
}

func (p *People) picURL(u *ident.User) string {
	h := p.ImageHost
	if h == "" {
		h = "https://images-eds.xboxlive.com"
	}
	return h + "/image?xuid=" + u.XUIDString() + "&format=png"
}

// ---- profile.xboxlive.com ----

func (p *People) setting(ctx context.Context, u *ident.User, id string) (string, bool) {
	switch id {
	case "Gamertag", "ModernGamertag", "UniqueModernGamertag", "GameDisplayName", "AppDisplayName":
		return u.Gamertag, true
	case "ModernGamertagSuffix", "RealName", "Watermarks", "PreferredColor", "SpeechAccessibility":
		return "", true
	case "Gamerscore":
		return p.gamerscore(ctx, u.AccountID), true
	case "TenureLevel":
		return "0", true
	case "GameDisplayPicRaw", "AppDisplayPicRaw", "PublicGamerpic":
		return p.picURL(u), true
	case "AccountTier":
		return "Gold", true
	case "XboxOneRep":
		return "GoodPlayer", true
	case "Bio":
		return u.Bio, true
	case "Location":
		return u.Country, true
	}
	return "", false
}

func (p *People) profileUser(ctx context.Context, u *ident.User, settings []string) map[string]any {
	ss := []any{}
	for _, id := range settings {
		if v, ok := p.setting(ctx, u, id); ok {
			ss = append(ss, map[string]any{"id": id, "value": v})
		}
	}
	return map[string]any{"id": u.XUIDString(), "hostId": u.XUIDString(), "settings": ss, "isSponsoredUser": false}
}

// Profile serves profile.xboxlive.com.
func (p *People) Profile(w http.ResponseWriter, r *http.Request) {
	c, err := p.Auth(r)
	if err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	ctx := r.Context()
	path := r.URL.Path
	if strings.EqualFold(strings.TrimRight(path, "/"), "/users/current/profile") {
		u, err := p.Dir.ByAccount(ctx, c.Account)
		if err != nil {
			p.write(w, http.StatusNotFound, map[string]any{"code": 404})
			return
		}
		p.write(w, http.StatusOK, map[string]any{
			"id":                   u.XUIDString(),
			"xuid":                 u.XUIDString(),
			"gamerTag":             u.Gamertag,
			"modernGamertag":       u.Gamertag,
			"modernGamertagSuffix": "",
			"uniqueModernGamertag": u.Gamertag,
		})
		return
	}
	if strings.EqualFold(path, "/users/batch/profile/settings") && r.Method == http.MethodPost {
		var req struct {
			UserIds  []string `json:"userIds"`
			Settings []string `json:"settings"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
		users := []any{}
		for _, id := range req.UserIds {
			x, err := strconv.ParseUint(id, 10, 64)
			if err != nil {
				continue
			}
			var u *ident.User
			if x == c.XUID {
				u, err = p.Dir.ByAccount(ctx, c.Account)
			} else {
				u, err = p.Dir.ByXUID(ctx, x)
			}
			if err == nil {
				users = append(users, p.profileUser(ctx, u, req.Settings))
			}
		}
		p.write(w, http.StatusOK, map[string]any{"profileUsers": users})
		return
	}
	settings := strings.Split(r.URL.Query().Get("settings"), ",")
	u, rest, ok := p.target(ctx, c, path)
	if !ok {
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}
	switch {
	case rest == "/profile/settings":
		p.write(w, http.StatusOK, map[string]any{"profileUsers": []any{p.profileUser(ctx, u, settings)}})
	case strings.HasPrefix(rest, "/profile/settings/people/"):
		users := []any{}
		for _, f := range p.friends(ctx, u.AccountID) {
			users = append(users, p.profileUser(ctx, f, settings))
		}
		p.write(w, http.StatusOK, map[string]any{"profileUsers": users})
	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
	}
}

// Image serves gamerpics: the account's avatar, else a plain tile.
func (p *People) Image(w http.ResponseWriter, r *http.Request) {
	var pic []byte
	if x, err := strconv.ParseUint(r.URL.Query().Get("xuid"), 10, 64); err == nil {
		if u, err := p.Dir.ByXUID(r.Context(), x); err == nil && p.Core != nil {
			pic, _ = p.Core.GetAvatar(r.Context(), u.AccountID, 256)
		}
	}
	if len(pic) == 0 {
		pic = defaultPic()
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Write(pic)
}

var (
	picOnce sync.Once
	picPNG  []byte
)

func defaultPic() []byte {
	picOnce.Do(func() {
		img := image.NewRGBA(image.Rect(0, 0, 64, 64))
		for y := 0; y < 64; y++ {
			for x := 0; x < 64; x++ {
				img.Set(x, y, color.RGBA{0x1f, 0x8a, 0xc0, 0xff})
			}
		}
		var b bytes.Buffer
		png.Encode(&b, img)
		picPNG = b.Bytes()
	})
	return picPNG
}

// ---- presence ----

func (p *People) record(x uint64) *presenceRec {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.presence[x]
	if r == nil || time.Since(r.At) > 2*heartbeat*time.Second {
		return nil
	}
	cp := *r
	return &cp
}

func (p *People) titleName(id string) string {
	if n, ok := p.TitleName[id]; ok {
		return n
	}
	return ""
}

// presenceJSON is one presence record.
func (p *People) presenceJSON(ctx context.Context, u *ident.User, coreOnline bool) map[string]any {
	rec := p.record(u.XUID)
	if rec == nil && p.Hub != nil && p.Hub.Online(u.XUID) {
		rec = &presenceRec{Title: p.Hub.TitleFor(u.XUID), State: "active", At: time.Now()}
	}
	if rec == nil {
		if coreOnline {
			return map[string]any{"xuid": u.XUIDString(), "state": "Online", "devices": []any{}}
		}
		return map[string]any{"xuid": u.XUIDString(), "state": "Offline"}
	}
	titles := []any{}
	if rec.Title != "" {
		t := map[string]any{"id": rec.Title, "name": p.titleName(rec.Title), "lastModified": ts(rec.At),
			"state": "active", "placement": "full"}
		if rec.Rich != "" {
			t["activity"] = map[string]any{"richPresence": rec.Rich}
		}
		titles = append(titles, t)
	}
	return map[string]any{"xuid": u.XUIDString(), "state": "Online",
		"devices": []any{map[string]any{"type": "Nintendo", "titles": titles}}}
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.0000000Z") }

func (p *People) coreOnline(ctx context.Context, us []*ident.User) map[string]bool {
	ids := make([]string, 0, len(us))
	for _, u := range us {
		ids = append(ids, u.AccountID)
	}
	out := map[string]bool{}
	if len(ids) == 0 || p.Core == nil {
		return out
	}
	pr, err := p.Core.GetPresence(ctx, ids)
	if err != nil {
		return out
	}
	for a := range pr {
		out[a] = true
	}
	return out
}

// Presence serves userpresence.xboxlive.com.
func (p *People) Presence(w http.ResponseWriter, r *http.Request) {
	c, err := p.Auth(r)
	if err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	ctx := r.Context()
	if strings.EqualFold(r.URL.Path, "/users/batch") && r.Method == http.MethodPost {
		var req struct {
			Users []string `json:"users"`
			Group string   `json:"group"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
		var us []*ident.User
		if req.Group != "" {
			us = p.friends(ctx, c.Account)
		}
		for _, id := range req.Users {
			if x, err := strconv.ParseUint(id, 10, 64); err == nil {
				if u, err := p.Dir.ByXUID(ctx, x); err == nil {
					us = append(us, u)
				}
			}
		}
		on := p.coreOnline(ctx, us)
		out := []any{}
		for _, u := range us {
			out = append(out, p.presenceJSON(ctx, u, on[u.AccountID]))
		}
		p.write(w, http.StatusOK, out)
		return
	}
	u, rest, ok := p.target(ctx, c, r.URL.Path)
	if !ok {
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}
	switch {
	case strings.HasPrefix(rest, "/devices/current/titles/current") && u.XUID == c.XUID:
		switch r.Method {
		case http.MethodPost:
			var req struct {
				State    string `json:"state"`
				Activity struct {
					RichPresence struct {
						ID string `json:"id"`
					} `json:"richPresence"`
				} `json:"activity"`
			}
			json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req)
			p.setPresence(u.XUID, c.Title, req.State, req.Activity.RichPresence.ID)
			w.Header().Set("X-Heartbeat-After", strconv.Itoa(heartbeat))
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			p.mu.Lock()
			delete(p.presence, u.XUID)
			p.mu.Unlock()
			p.publishPresence(u.XUID, c.Title, false)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	case rest == "" || rest == "/":
		on := p.coreOnline(ctx, []*ident.User{u})
		p.write(w, http.StatusOK, p.presenceJSON(ctx, u, on[u.AccountID]))
	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
	}
}

func (p *People) setPresence(x uint64, title, state, rich string) {
	p.mu.Lock()
	if p.presence == nil {
		p.presence = map[uint64]*presenceRec{}
	}
	old := p.presence[x]
	fresh := old == nil || time.Since(old.At) > 2*heartbeat*time.Second
	if state == "" {
		state = "active"
	}
	p.presence[x] = &presenceRec{Title: title, State: state, Rich: rich, At: time.Now()}
	p.mu.Unlock()
	if fresh {
		p.publishPresence(x, title, true)
	}
}

// PresenceResource answers presence subscriptions with the current record.
func (p *People) PresenceResource(c *rta.Conn, uri string) (any, bool) {
	low := strings.ToLower(uri)
	if !strings.HasPrefix(low, "https://userpresence.xboxlive.com/users/xuid(") {
		return nil, false
	}
	m := regexp.MustCompile(`xuid\((\d+)\)`).FindStringSubmatch(low)
	if m == nil {
		return nil, true
	}
	x, _ := strconv.ParseUint(m[1], 10, 64)
	u, err := p.Dir.ByXUID(context.Background(), x)
	if err != nil {
		return nil, true
	}
	on := p.coreOnline(context.Background(), []*ident.User{u})
	return p.presenceJSON(context.Background(), u, on[u.AccountID]), true
}

func (p *People) publishPresence(x uint64, title string, online bool) {
	if p.Hub == nil {
		return
	}
	xs := strconv.FormatUint(x, 10)
	state := "Nintendo:false"
	ts := "Ended"
	if online {
		state, ts = "Nintendo:true", "Started"
	}
	p.Hub.Broadcast(rta.Prefix("https://userpresence.xboxlive.com/users/xuid("+xs+")/devices"), state)
	if title != "" {
		p.Hub.Broadcast(rta.Prefix("https://userpresence.xboxlive.com/users/xuid("+xs+")/titles/"+title), ts)
	}
}

// ---- social.xboxlive.com and peoplehub.xboxlive.com ----

func (p *People) publishSocialChange(ownerXUID uint64, notifType string, targetXUID uint64) {
	if p.Hub == nil {
		return
	}
	xs := strconv.FormatUint(ownerXUID, 10)
	data := map[string]any{
		"NotificationType": notifType,
		"Xuids":            []string{strconv.FormatUint(targetXUID, 10)},
	}
	p.Hub.ToXUID(ownerXUID, rta.Prefix("http://social.xboxlive.com/users/xuid("+xs+")/friends"), data)
}

func (p *People) resolveSocialTarget(ctx context.Context, xuidStr, gtStr string) (*ident.User, bool) {
	if xuidStr != "" {
		x, err := strconv.ParseUint(xuidStr, 10, 64)
		if err != nil {
			return nil, false
		}
		u, err := p.Dir.ByXUID(ctx, x)
		return u, err == nil
	}
	u, err := p.Dir.ByGamertag(ctx, gtStr)
	return u, err == nil
}

// Social serves social.xboxlive.com/users/{who}/people (list, add by xuid/gt,
// and remove by xuid/gt).
func (p *People) Social(w http.ResponseWriter, r *http.Request) {
	c, err := p.Auth(r)
	if err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	ctx := r.Context()
	u, rest, rawRest, ok := p.targetRaw(ctx, c, r.URL.Path)
	if !ok || !strings.HasPrefix(rest, "/people") {
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}
	if m := socialTargetRe.FindStringSubmatch(rawRest); m != nil {
		if u.AccountID != c.Account {
			p.write(w, http.StatusForbidden, map[string]any{"code": 403})
			return
		}
		sw, canWrite := p.Core.(SocialCore)
		if !canWrite {
			p.write(w, http.StatusServiceUnavailable, map[string]any{"code": 503})
			return
		}
		target, found := p.resolveSocialTarget(ctx, m[2], m[3])
		if !found {
			p.write(w, http.StatusNotFound, map[string]any{"code": 404, "description": "user not found"})
			return
		}
		if target.AccountID == c.Account {
			p.write(w, http.StatusBadRequest, map[string]any{"code": 400, "description": "cannot add self"})
			return
		}
		switch r.Method {
		case http.MethodPut, http.MethodPost:
			io.Copy(io.Discard, io.LimitReader(r.Body, 16<<10))
			rel, err := sw.GetRelationship(ctx, c.Account, target.AccountID)
			if err != nil {
				p.Log.Warn("social: relationship lookup failed", "err", err)
				p.write(w, http.StatusServiceUnavailable, map[string]any{"code": 503})
				return
			}
			switch rel {
			case core.RelBlockedBySelf, core.RelBlockedByOther:
				p.write(w, http.StatusForbidden, map[string]any{"code": 403, "description": "blocked"})
				return
			case core.RelFriends:
				p.publishSocialChange(c.XUID, "Added", target.XUID)
				w.WriteHeader(http.StatusNoContent)
				return
			case core.RelPendingIncoming:
				if _, err := sw.AcceptFriend(ctx, c.Account, target.AccountID); err != nil {
					p.Log.Warn("social: accept friend failed", "err", err)
					p.write(w, http.StatusServiceUnavailable, map[string]any{"code": 503})
					return
				}
				p.Log.Info("social friend accepted", "actor", c.XUID, "target", target.XUID)
				p.publishSocialChange(c.XUID, "Added", target.XUID)
				p.publishSocialChange(target.XUID, "Added", c.XUID)
				w.WriteHeader(http.StatusNoContent)
				return
			case core.RelPendingOutgoing:
				p.publishSocialChange(c.XUID, "Added", target.XUID)
				w.WriteHeader(http.StatusNoContent)
				return
			default:
				st, err := sw.RequestFriend(ctx, c.Account, target.AccountID)
				if err != nil {
					if core.IsCode(err, core.CodeFailedPrecond) {
						// Race: the other player sent a request first; accept it.
						if r2, rerr := sw.GetRelationship(ctx, c.Account, target.AccountID); rerr == nil && r2 == core.RelPendingIncoming {
							if _, aerr := sw.AcceptFriend(ctx, c.Account, target.AccountID); aerr == nil {
								p.publishSocialChange(c.XUID, "Added", target.XUID)
								p.publishSocialChange(target.XUID, "Added", c.XUID)
								w.WriteHeader(http.StatusNoContent)
								return
							}
						}
						p.write(w, http.StatusForbidden, map[string]any{"code": 403})
						return
					}
					p.Log.Warn("social: request friend failed", "err", err)
					p.write(w, http.StatusServiceUnavailable, map[string]any{"code": 503})
					return
				}
				p.Log.Info("social friend requested", "actor", c.XUID, "target", target.XUID, "state", st)
				p.publishSocialChange(c.XUID, "Added", target.XUID)
				if st == core.FriendStateAccepted {
					p.publishSocialChange(target.XUID, "Added", c.XUID)
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		case http.MethodDelete:
			io.Copy(io.Discard, io.LimitReader(r.Body, 16<<10))
			if err := sw.RemoveFriend(ctx, c.Account, target.AccountID); err != nil {
				p.Log.Warn("social: remove friend failed", "err", err)
				p.write(w, http.StatusServiceUnavailable, map[string]any{"code": 503})
				return
			}
			p.Log.Info("social friend removed", "actor", c.XUID, "target", target.XUID)
			p.publishSocialChange(c.XUID, "Removed", target.XUID)
			p.publishSocialChange(target.XUID, "Removed", c.XUID)
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
	}

	people := []any{}
	if !strings.EqualFold(r.URL.Query().Get("view"), "Favorite") {
		seen := map[string]bool{}
		for _, f := range p.friends(ctx, u.AccountID) {
			seen[f.AccountID] = true
			people = append(people, map[string]any{"xuid": f.XUIDString(), "isFavorite": false, "isFollowingCaller": true, "socialNetworks": []any{}})
		}
		if u.AccountID == c.Account {
			for _, f := range p.outgoingFriends(ctx, u.AccountID) {
				if !seen[f.AccountID] {
					people = append(people, map[string]any{"xuid": f.XUIDString(), "isFavorite": false, "isFollowingCaller": false, "socialNetworks": []any{}})
				}
			}
		}
	}
	p.write(w, http.StatusOK, map[string]any{"totalCount": len(people), "people": people})
}

// PeopleHub serves peoplehub.xboxlive.com (the Social Manager's graph for both
// XSAPI v3 /people/social and v4+ /people/friends, plus batch, xuids, search).
func (p *People) PeopleHub(w http.ResponseWriter, r *http.Request) {
	c, err := p.Auth(r)
	if err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	ctx := r.Context()
	u, rest, _, ok := p.targetRaw(ctx, c, r.URL.Path)
	if !ok {
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}
	type personEntry struct {
		u                 *ident.User
		isFriend          bool
		isFollowedBy      bool
		isFollowingCaller bool
		showPresence      bool
	}
	var entries []personEntry
	friendSet := map[string]bool{}
	outgoingSet := map[string]bool{}
	loadRelSets := func(acct string) {
		for _, f := range p.friends(ctx, acct) {
			friendSet[f.AccountID] = true
		}
		if acct == c.Account {
			for _, f := range p.outgoingFriends(ctx, acct) {
				outgoingSet[f.AccountID] = true
			}
		}
	}
	switch {
	case strings.HasPrefix(rest, "/people/social") || strings.HasPrefix(rest, "/people/friends"):
		seen := map[string]bool{}
		for _, f := range p.friends(ctx, u.AccountID) {
			seen[f.AccountID] = true
			entries = append(entries, personEntry{u: f, isFriend: true, isFollowedBy: true, isFollowingCaller: true, showPresence: true})
		}
		if u.AccountID == c.Account {
			for _, f := range p.outgoingFriends(ctx, u.AccountID) {
				if !seen[f.AccountID] {
					entries = append(entries, personEntry{u: f, isFriend: false, isFollowedBy: true, isFollowingCaller: false, showPresence: false})
				}
			}
		}
	case strings.HasPrefix(rest, "/people/batch"):
		var req struct {
			Xuids []string `json:"xuids"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
		loadRelSets(c.Account)
		for _, id := range req.Xuids {
			if x, err := strconv.ParseUint(strings.TrimSpace(id), 10, 64); err == nil {
				var v *ident.User
				if x == c.XUID {
					v, err = p.Dir.ByAccount(ctx, c.Account)
				} else {
					v, err = p.Dir.ByXUID(ctx, x)
				}
				if err == nil {
					fr := friendSet[v.AccountID]
					entries = append(entries, personEntry{
						u: v, isFriend: fr, isFollowedBy: fr || outgoingSet[v.AccountID],
						isFollowingCaller: fr, showPresence: fr || v.AccountID == c.Account,
					})
				}
			}
		}
	case peopleXUIDsRe.MatchString(rest):
		m := peopleXUIDsRe.FindStringSubmatch(rest)
		loadRelSets(c.Account)
		for _, id := range strings.Split(m[1], ",") {
			if x, err := strconv.ParseUint(strings.TrimSpace(id), 10, 64); err == nil {
				var v *ident.User
				if x == c.XUID {
					v, err = p.Dir.ByAccount(ctx, c.Account)
				} else {
					v, err = p.Dir.ByXUID(ctx, x)
				}
				if err == nil {
					fr := friendSet[v.AccountID]
					entries = append(entries, personEntry{
						u: v, isFriend: fr, isFollowedBy: fr || outgoingSet[v.AccountID],
						isFollowingCaller: fr, showPresence: fr || v.AccountID == c.Account,
					})
				}
			}
		}
	case strings.HasPrefix(rest, "/people/search"):
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q != "" {
			if v, err := p.Dir.ByGamertag(ctx, q); err == nil {
				loadRelSets(c.Account)
				fr := friendSet[v.AccountID]
				entries = append(entries, personEntry{
					u: v, isFriend: fr, isFollowedBy: fr || outgoingSet[v.AccountID],
					isFollowingCaller: fr, showPresence: fr || v.AccountID == c.Account,
				})
			}
		}
	case strings.HasPrefix(rest, "/people/recommendations"):
		p.write(w, http.StatusOK, map[string]any{"people": []any{}})
		return
	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}

	var presUsers []*ident.User
	for _, e := range entries {
		if e.showPresence {
			presUsers = append(presUsers, e.u)
		}
	}
	on := p.coreOnline(ctx, presUsers)
	people := []any{}
	for _, e := range entries {
		f := e.u
		state := "Offline"
		text := "Offline"
		details := []any{}
		if e.showPresence {
			pr := p.presenceJSON(ctx, f, on[f.AccountID])
			state, _ = pr["state"].(string)
			rec := p.record(f.XUID)
			if rec == nil && p.Hub != nil && p.Hub.Online(f.XUID) {
				rec = &presenceRec{Title: p.Hub.TitleFor(f.XUID), State: "active"}
			}
			if rec != nil && rec.Title != "" {
				tn := p.titleName(rec.Title)
				details = append(details, map[string]any{"Device": "Nintendo", "PresenceText": tn, "State": "active", "TitleId": rec.Title, "IsPrimary": true})
				if tn != "" {
					text = tn
				} else {
					text = "Online"
				}
			} else if state == "Online" {
				details = append(details, map[string]any{"Device": "Nintendo", "PresenceText": "Online", "State": "active", "TitleId": "", "IsPrimary": true})
				text = "Online"
			}
		}
		people = append(people, map[string]any{
			"xuid": f.XUIDString(), "isFriend": e.isFriend, "isFavorite": false,
			"isFollowingCaller": e.isFollowingCaller, "isFollowedByCaller": e.isFollowedBy,
			"isIdentityShared": false, "displayName": f.Gamertag, "realName": "", "displayPicRaw": p.picURL(f),
			"showUserAsAvatar": "0", "gamertag": f.Gamertag, "modernGamertag": f.Gamertag, "modernGamertagSuffix": "",
			"uniqueModernGamertag": f.Gamertag, "gamerScore": p.gamerscore(ctx, f.AccountID), "xboxOneRep": "GoodPlayer", "useAvatar": false,
			"presenceState": state, "presenceText": text, "presenceDetails": details,
			"titleHistory":   map[string]any{"LastTimePlayed": nil},
			"preferredColor": map[string]any{"primaryColor": "107c10", "secondaryColor": "102b14", "tertiaryColor": "155715"},
		})
	}
	p.write(w, http.StatusOK, map[string]any{"people": people})
}

// ---- privacy, notify, stats and the rest ----

// Privacy allows everything the account core allows; blocks already hide
// people from the friend list.
func (p *People) Privacy(w http.ResponseWriter, r *http.Request) {
	if _, err := p.Auth(r); err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	low := strings.ToLower(r.URL.Path)
	switch {
	case strings.HasSuffix(low, "/people/avoid"), strings.HasSuffix(low, "/people/mute"):
		p.write(w, http.StatusOK, map[string]any{"users": []any{}})
	case strings.HasSuffix(low, "/permission/validate") && r.Method == http.MethodGet:
		p.write(w, http.StatusOK, map[string]any{"isAllowed": true, "reasons": []any{}})
	case strings.HasSuffix(low, "/permission/validate"):
		var req struct {
			Users       []map[string]any `json:"users"`
			Permissions []string         `json:"permissions"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
		resps := []any{}
		for _, u := range req.Users {
			perms := []any{}
			for _, pm := range req.Permissions {
				perms = append(perms, map[string]any{"permission": pm, "isAllowed": true, "reasons": []any{}})
			}
			resps = append(resps, map[string]any{"user": u, "permissions": perms})
		}
		p.write(w, http.StatusOK, map[string]any{"responses": resps})
	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
	}
}

// Notify serves notify.xboxlive.com endpoint registration.
func (p *People) Notify(w http.ResponseWriter, r *http.Request) {
	if _, err := p.Auth(r); err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	low := strings.ToLower(r.URL.Path)
	switch {
	case low == "/system/notifications/endpoints" && r.Method == http.MethodPost:
		io.Copy(io.Discard, io.LimitReader(r.Body, 64<<10))
		p.write(w, http.StatusOK, map[string]any{"endpointId": rta.NewID()})
	case strings.HasPrefix(low, "/system/notifications/endpoints/"):
		w.WriteHeader(http.StatusOK)
	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
	}
}

// UserStats serves userstats.xboxlive.com (XSAPI batch and single-user stat
// reads). Returning an empty "users" array on POST /batch?operation=read causes
// Minecraft Bedrock Switch clients to read past XSAPI's 8-byte result buffer
// without checking resultsCount > 0, so every requested user (defaulting to the
// caller) is returned with its requested SCIDs and empty stat lists.
func (p *People) UserStats(w http.ResponseWriter, r *http.Request) {
	c, err := p.Auth(r)
	if err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	low := strings.ToLower(r.URL.Path)
	switch {
	case strings.HasPrefix(low, "/batch") && r.Method == http.MethodPost:
		var req struct {
			RequestedUsers []string `json:"requestedusers"`
			RequestedSCIDs []struct {
				SCID string `json:"scid"`
			} `json:"requestedscids"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
		scids := make([]map[string]any, 0, len(req.RequestedSCIDs))
		for _, rs := range req.RequestedSCIDs {
			if id := strings.TrimSpace(rs.SCID); id != "" {
				scids = append(scids, map[string]any{"scid": id, "stats": []any{}})
			}
		}
		xuids := make([]string, 0, len(req.RequestedUsers))
		for _, u := range req.RequestedUsers {
			if x := strings.TrimSpace(u); x != "" {
				xuids = append(xuids, x)
			}
		}
		if len(xuids) == 0 {
			xuids = []string{strconv.FormatUint(c.XUID, 10)}
		}
		users := make([]map[string]any, 0, len(xuids))
		for _, x := range xuids {
			users = append(users, map[string]any{"xuid": x, "scids": scids})
		}
		p.write(w, http.StatusOK, map[string]any{"groups": []any{}, "users": users})
	case strings.Contains(low, "/stats") && r.Method == http.MethodGet:
		xuidStr := strconv.FormatUint(c.XUID, 10)
		if u, _, ok := p.target(r.Context(), c, r.URL.Path); ok && u != nil {
			xuidStr = u.XUIDString()
		}
		scids := []map[string]any{}
		if idx := strings.Index(low, "/scids/"); idx >= 0 {
			rest := r.URL.Path[idx+len("/scids/"):]
			if scid, _, ok := strings.Cut(rest, "/"); ok && strings.TrimSpace(scid) != "" {
				scids = append(scids, map[string]any{"scid": strings.TrimSpace(scid), "stats": []any{}})
			}
		}
		p.write(w, http.StatusOK, map[string]any{
			"groups": []any{},
			"users":  []map[string]any{{"xuid": xuidStr, "scids": scids}},
		})
	case r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete:
		io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		w.WriteHeader(http.StatusOK)
	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
	}
}

// Empty answers the services a title may touch but nothing depends on:
// stats, achievements, title storage, string verification, multiplayer
// activity and leaderboards.
func (p *People) Empty(w http.ResponseWriter, r *http.Request) {
	if _, err := p.Auth(r); err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	low := strings.ToLower(r.URL.Path)
	switch {
	case strings.HasSuffix(low, "/system/strings/validate"):
		var req struct {
			StringsToVerify []string `json:"stringstoVerify"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req)
		res := []any{}
		for range req.StringsToVerify {
			res = append(res, map[string]any{"resultCode": "Success"})
		}
		p.write(w, http.StatusOK, map[string]any{"verifyStringResult": res})
	case strings.Contains(low, "/activities/query"):
		p.write(w, http.StatusOK, map[string]any{"userActivities": []any{}})
	case strings.Contains(low, "/achievements"):
		p.write(w, http.StatusOK, map[string]any{"achievements": []any{}, "pagingInfo": map[string]any{"continuationToken": nil, "totalRecords": 0}})
	case strings.Contains(low, "/stats") || strings.HasPrefix(low, "/batch"):
		p.write(w, http.StatusOK, map[string]any{"users": []any{}, "groups": []any{}})
	case strings.Contains(low, "/clubs"):
		p.write(w, http.StatusOK, map[string]any{"clubs": []any{}, "activityItems": []any{}})
	case strings.Contains(low, "/screenshots") || strings.Contains(low, "/media") || strings.Contains(low, "/posts") || strings.Contains(low, "/comments"):
		p.write(w, http.StatusOK, map[string]any{"values": []any{}, "activityItems": []any{}, "pagingInfo": map[string]any{"continuationToken": nil, "totalRecords": 0}})
	case strings.Contains(low, "/reputation"):
		p.write(w, http.StatusOK, map[string]any{"overallReputation": "GoodPlayer", "reputationScore": 100})
	case r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete:
		io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20))
		w.WriteHeader(http.StatusOK)
	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
	}
}

// ErasePresence drops the in-memory presence record of xuid (account erasure).
func (p *People) ErasePresence(xuid uint64) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.presence[xuid]; !ok {
		return 0
	}
	delete(p.presence, xuid)
	return 1
}
