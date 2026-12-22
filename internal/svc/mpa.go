package svc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openpak/xbl/internal/core"
	"github.com/openpak/xbl/internal/rta"
)

type mpaKey struct {
	TitleID uint32
	XUID    uint64
}

type mpaActivity struct {
	TitleID          uint32
	XUID             uint64
	AccountID        string
	SequenceNumber   int64
	ConnectionString string
	JoinRestriction  string
	MaxPlayers       int
	CurrentPlayers   int
	GroupID          string
	Platform         string
	UpdatedAt        time.Time
}

func parseMPAXUID(seg string, callerXUID uint64) (uint64, bool) {
	low := strings.ToLower(strings.TrimSpace(seg))
	if low == "me" {
		return callerXUID, true
	}
	if strings.HasPrefix(low, "xuid(") && strings.HasSuffix(low, ")") {
		low = low[len("xuid(") : len(low)-1]
	}
	x, err := strconv.ParseUint(low, 10, 64)
	if err != nil || x == 0 {
		return 0, false
	}
	return x, true
}

// MultiplayerActivity serves multiplayeractivity.xboxlive.com (MPA v1):
//   - PUT    /titles/{titleId}/users/{xuid}/activities
//   - DELETE /titles/{titleId}/users/{xuid}/activities
//   - POST   /titles/{titleId}/activities/query
//   - POST   /titles/{titleId}/invites
//   - POST   /titles/{titleId}/recentplayers
func (p *People) MultiplayerActivity(w http.ResponseWriter, r *http.Request) {
	c, err := p.Auth(r)
	if err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	parts := splitPath(r.URL.Path)
	if len(parts) < 3 || !strings.EqualFold(parts[0], "titles") {
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}
	tid64, err := strconv.ParseUint(parts[1], 10, 32)
	if err != nil || tid64 == 0 {
		p.write(w, http.StatusBadRequest, map[string]any{"code": 400, "message": "invalid titleId"})
		return
	}
	titleID := uint32(tid64)

	switch {
	case len(parts) == 5 && strings.EqualFold(parts[2], "users") && strings.EqualFold(parts[4], "activities"):
		targetXUID, ok := parseMPAXUID(parts[3], c.XUID)
		if !ok {
			p.write(w, http.StatusBadRequest, map[string]any{"code": 400, "message": "invalid xuid"})
			return
		}
		if targetXUID != c.XUID {
			p.write(w, http.StatusForbidden, map[string]any{"code": 403, "message": "cannot modify another user's activity"})
			return
		}
		switch r.Method {
		case http.MethodPut:
			p.putMPAActivity(w, r, c, titleID)
		case http.MethodDelete:
			p.deleteMPAActivity(w, r, c, titleID)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}

	case len(parts) == 4 && strings.EqualFold(parts[2], "activities") && strings.EqualFold(parts[3], "query") && r.Method == http.MethodPost:
		p.queryMPAActivities(w, r, c, titleID)

	case len(parts) == 3 && strings.EqualFold(parts[2], "invites") && r.Method == http.MethodPost:
		p.sendMPAInvites(w, r, c, titleID)

	case len(parts) == 3 && strings.EqualFold(parts[2], "recentplayers") && r.Method == http.MethodPost:
		io.Copy(io.Discard, io.LimitReader(r.Body, 256<<10))
		w.WriteHeader(http.StatusOK)

	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
	}
}

func (p *People) putMPAActivity(w http.ResponseWriter, r *http.Request, c *Caller, titleID uint32) {
	var req struct {
		SequenceNumber   int64  `json:"sequenceNumber"`
		ConnectionString string `json:"connectionString"`
		JoinRestriction  string `json:"joinRestriction"`
		MaxPlayers       int    `json:"maxPlayers"`
		CurrentPlayers   int    `json:"currentPlayers"`
		GroupID          string `json:"groupId"`
		Platform         string `json:"platform"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		p.write(w, http.StatusBadRequest, map[string]any{"code": 400, "message": "bad json"})
		return
	}
	if req.JoinRestriction == "" {
		req.JoinRestriction = "Followed"
	}
	if req.Platform == "" {
		req.Platform = "Nintendo"
	}
	now := time.Now().UTC()
	if p.Now != nil {
		now = p.Now().UTC()
	}
	key := mpaKey{TitleID: titleID, XUID: c.XUID}
	p.mu.Lock()
	if p.activities == nil {
		p.activities = map[mpaKey]*mpaActivity{}
	}
	if cur := p.activities[key]; cur != nil && req.SequenceNumber != 0 && cur.SequenceNumber > req.SequenceNumber {
		p.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	}
	p.activities[key] = &mpaActivity{
		TitleID:          titleID,
		XUID:             c.XUID,
		AccountID:        c.Account,
		SequenceNumber:   req.SequenceNumber,
		ConnectionString: req.ConnectionString,
		JoinRestriction:  req.JoinRestriction,
		MaxPlayers:       req.MaxPlayers,
		CurrentPlayers:   req.CurrentPlayers,
		GroupID:          req.GroupID,
		Platform:         req.Platform,
		UpdatedAt:        now,
	}
	p.mu.Unlock()
	if p.Log != nil {
		p.Log.Info("mpa set activity", "title", titleID, "xuid", c.XUID, "restriction", req.JoinRestriction, "players", req.CurrentPlayers, "max", req.MaxPlayers)
	}
	w.WriteHeader(http.StatusOK)
}

func (p *People) deleteMPAActivity(w http.ResponseWriter, r *http.Request, c *Caller, titleID uint32) {
	var req struct {
		SequenceNumber int64 `json:"sequenceNumber"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req)
	key := mpaKey{TitleID: titleID, XUID: c.XUID}
	p.mu.Lock()
	if cur := p.activities[key]; cur != nil && (req.SequenceNumber == 0 || req.SequenceNumber >= cur.SequenceNumber) {
		delete(p.activities, key)
	}
	p.mu.Unlock()
	if p.Log != nil {
		p.Log.Info("mpa delete activity", "title", titleID, "xuid", c.XUID)
	}
	w.WriteHeader(http.StatusOK)
}

func (p *People) queryMPAActivities(w http.ResponseWriter, r *http.Request, c *Caller, titleID uint32) {
	var req struct {
		Users []string `json:"users"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		p.write(w, http.StatusBadRequest, map[string]any{"code": 400, "message": "bad json"})
		return
	}
	ctx := r.Context()
	friendSet := map[string]bool{}
	if p.Core != nil {
		if fs, err := p.Core.ListFriends(ctx, c.Account); err == nil {
			for _, f := range fs {
				friendSet[f.AccountID] = true
			}
		}
	}

	p.mu.Lock()
	var matched []*mpaActivity
	seen := map[uint64]bool{}
	for _, raw := range req.Users {
		x, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
		if err != nil || x == 0 || seen[x] {
			continue
		}
		seen[x] = true
		if act := p.activities[mpaKey{TitleID: titleID, XUID: x}]; act != nil {
			cp := *act
			matched = append(matched, &cp)
		}
	}
	p.mu.Unlock()

	userActivities := make([]any, 0, len(matched))
	for _, act := range matched {
		if !p.canViewMPAActivity(ctx, c, act, friendSet) {
			continue
		}
		a := map[string]any{
			"titleId":          act.TitleID, // XSAPI requires JSON integer
			"connectionString": act.ConnectionString,
			"joinRestriction":  act.JoinRestriction,
			"maxPlayers":       act.MaxPlayers,
			"currentPlayers":   act.CurrentPlayers,
			"groupId":          act.GroupID,
			"platform":         act.Platform,
		}
		userActivities = append(userActivities, map[string]any{
			"userId":     strconv.FormatUint(act.XUID, 10),
			"activities": []any{a},
		})
	}
	p.write(w, http.StatusOK, map[string]any{"userActivities": userActivities})
}

func (p *People) canViewMPAActivity(ctx context.Context, c *Caller, act *mpaActivity, friendSet map[string]bool) bool {
	if act.XUID == c.XUID || act.AccountID == c.Account {
		return true
	}
	if friendSet[act.AccountID] {
		return true
	}
	if !strings.EqualFold(act.JoinRestriction, "Public") {
		return false
	}
	if sw, ok := p.Core.(SocialCore); ok {
		if rel, err := sw.GetRelationship(ctx, c.Account, act.AccountID); err == nil {
			if rel == core.RelBlockedBySelf || rel == core.RelBlockedByOther {
				return false
			}
		}
	}
	return true
}

func (p *People) sendMPAInvites(w http.ResponseWriter, r *http.Request, c *Caller, titleID uint32) {
	var req struct {
		Platform         string   `json:"platform"`
		ConnectionString string   `json:"connectionString"`
		InvitedUsers     []string `json:"invitedUsers"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		p.write(w, http.StatusBadRequest, map[string]any{"code": 400, "message": "bad json"})
		return
	}
	if p.Hub == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	ctx := r.Context()
	sender, err := p.Dir.ByAccount(ctx, c.Account)
	if err != nil {
		p.write(w, http.StatusForbidden, map[string]any{"code": 403})
		return
	}
	connStr := req.ConnectionString
	if connStr == "" {
		p.mu.Lock()
		if act := p.activities[mpaKey{TitleID: titleID, XUID: c.XUID}]; act != nil {
			connStr = act.ConnectionString
		}
		p.mu.Unlock()
	}
	tidStr := strconv.FormatUint(uint64(titleID), 10)
	tname := p.titleName(tidStr)
	if tname == "" {
		tname = "OpenPak"
	}
	now := time.Now().UTC()
	if p.Now != nil {
		now = p.Now().UTC()
	}
	exp := ts(now.Add(time.Hour))

	for _, raw := range req.InvitedUsers {
		invXUID, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
		if err != nil || invXUID == 0 || invXUID == c.XUID {
			continue
		}
		// Enforce blocks if social core is available.
		if sw, ok := p.Core.(SocialCore); ok {
			if target, err := p.Dir.ByXUID(ctx, invXUID); err == nil {
				if rel, err := sw.GetRelationship(ctx, c.Account, target.AccountID); err == nil {
					if rel == core.RelBlockedBySelf || rel == core.RelBlockedByOther {
						continue
					}
				}
			}
		}
		data := map[string]any{
			"notificationData": map[string]any{
				"sender": map[string]any{
					"xuid":                 sender.XUIDString(),
					"imageUrl":             p.picURL(sender),
					"gamertag":             sender.Gamertag,
					"modernGamertag":       sender.Gamertag,
					"modernGamertagSuffix": "",
					"uniqueModernGamertag": sender.Gamertag,
				},
				"invitedUser":      strconv.FormatUint(invXUID, 10),
				"titleName":        tname,
				"titleImageUrl":    "",
				"connectionString": connStr,
				"expirationTime":   exp,
			},
		}
		n := p.Hub.ToXUID(invXUID, rta.Prefix("https://notify.xboxlive.com/users/"), data)
		if p.Log != nil {
			p.Log.Info("mpa invite delivered", "title", titleID, "from", c.XUID, "to", invXUID, "subscriptions", n)
		}
	}
	w.WriteHeader(http.StatusOK)
}

// ClearActivitiesForXUID drops all live MPA activities for xuid (on RTA
// disconnect or account erasure) and returns the number removed.
func (p *People) ClearActivitiesForXUID(xuid uint64) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for k := range p.activities {
		if k.XUID == xuid {
			delete(p.activities, k)
			n++
		}
	}
	return n
}
