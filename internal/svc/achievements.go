package svc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openpak/xbl/internal/ach"
)

const achNetwork = "xbox"

// Achievements is the subset of openpak-achievements xbl uses.
type Achievements interface {
	Unlock(ctx context.Context, network, title, account string, items []ach.UnlockItem) ([]ach.Unlocked, error)
	ListUnlocks(ctx context.Context, network, title, account string, includeProgress bool) ([]ach.TitleUnlocks, error)
	GetCatalogue(ctx context.Context, network, title string, includeHidden bool) (ach.Catalogue, error)
	ListTitles(ctx context.Context, account, network string) ([]ach.TitleSummary, error)
}

// Achievements serves achievements.xboxlive.com (XSAPI v2 Title-Managed
// Achievements read and progress-update endpoints), backed by OpenPak's
// neutral achievements core.
func (p *People) Achievements(w http.ResponseWriter, r *http.Request) {
	c, err := p.Auth(r)
	if err != nil {
		p.write(w, http.StatusUnauthorized, nil)
		return
	}
	ctx := r.Context()
	u, rest, ok := p.target(ctx, c, r.URL.Path)
	if !ok {
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}
	// rest is lowercase:
	//   /achievements
	//   /achievements/{scid}/{achievementId}
	//   /achievements/{scid}/update/{titleId}
	trimmed := strings.TrimSuffix(rest, "/")
	if !strings.HasPrefix(trimmed, "/achievements") {
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}
	segs := splitPath(strings.TrimPrefix(trimmed, "/achievements"))

	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if len(segs) >= 2 && segs[1] == "update" {
			titleID := ""
			if len(segs) >= 3 {
				titleID = segs[2]
			}
			p.updateAchievements(w, r, c, u.AccountID, titleID)
			return
		}
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
		return
	}
	if r.Method != http.MethodGet {
		p.write(w, http.StatusMethodNotAllowed, map[string]any{"code": 405})
		return
	}

	if u.AccountID != c.Account && !p.isFriend(ctx, c.Account, u.AccountID) {
		p.write(w, http.StatusForbidden, map[string]any{"code": 403})
		return
	}
	switch len(segs) {
	case 0:
		p.listAchievements(w, r, c, u.AccountID, "", "")
	case 2:
		p.listAchievements(w, r, c, u.AccountID, segs[0], segs[1])
	default:
		p.write(w, http.StatusNotFound, map[string]any{"code": 404})
	}
}

func (p *People) updateAchievements(w http.ResponseWriter, r *http.Request, c *Caller, targetAccount, pathTitle string) {
	if targetAccount != c.Account {
		p.write(w, http.StatusForbidden, map[string]any{"code": 403})
		return
	}
	var req struct {
		Action          string          `json:"action"`
		ServiceConfigID string          `json:"serviceConfigId"`
		TitleID         json.RawMessage `json:"titleId"`
		Achievements    []struct {
			ID              string `json:"id"`
			PercentComplete int    `json:"percentComplete"`
		} `json:"achievements"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		p.write(w, http.StatusBadRequest, map[string]any{"code": 400})
		return
	}
	titleID := strings.TrimSpace(pathTitle)
	if titleID == "" {
		titleID = parseTitleIDJSON(req.TitleID)
	}
	if titleID == "" {
		titleID = c.Title
	}
	if titleID == "" || len(req.Achievements) == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	if p.Ach == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	now := time.Now().UTC().Unix()
	if p.Now != nil {
		now = p.Now().UTC().Unix()
	}
	seen := map[string]bool{}
	items := make([]ach.UnlockItem, 0, len(req.Achievements))
	for _, a := range req.Achievements {
		id := strings.TrimSpace(a.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		pct := a.PercentComplete
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		item := ach.UnlockItem{AchievementID: id, Progress: uint32(pct)}
		if pct >= 100 {
			item.UnlockedUnix = now
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	if _, err := p.Ach.Unlock(r.Context(), achNetwork, titleID, c.Account, items); err != nil {
		p.Log.Warn("achievements: unlock failed", "title", titleID, "err", err)
		p.write(w, http.StatusServiceUnavailable, map[string]any{"code": 503})
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (p *People) listAchievements(w http.ResponseWriter, r *http.Request, c *Caller, targetAccount, scid, singleID string) {
	empty := map[string]any{
		"achievements": []any{},
		"pagingInfo":   map[string]any{"continuationToken": nil, "totalRecords": 0},
	}
	if p.Ach == nil {
		p.write(w, http.StatusOK, empty)
		return
	}
	q := r.URL.Query()
	titleID := strings.TrimSpace(q.Get("titleId"))
	if titleID == "" && singleID != "" {
		titleID = c.Title
	}
	unlockedOnly := strings.EqualFold(q.Get("unlockedOnly"), "true") || q.Get("unlockedOnly") == "1"
	maxItems := 100
	if v, err := strconv.Atoi(q.Get("maxItems")); err == nil && v > 0 {
		maxItems = min(v, 500)
	}
	offset := 0
	if tok := q.Get("continuationToken"); tok != "" {
		if v, err := strconv.Atoi(tok); err == nil && v >= 0 {
			offset = v
		}
	} else if sk := q.Get("skipItems"); sk != "" {
		if v, err := strconv.Atoi(sk); err == nil && v >= 0 {
			offset = v
		}
	}

	ctx := r.Context()
	unlocks, err := p.Ach.ListUnlocks(ctx, achNetwork, titleID, targetAccount, !unlockedOnly)
	if err != nil {
		p.Log.Warn("achievements: list failed", "title", titleID, "err", err)
		p.write(w, http.StatusOK, empty)
		return
	}

	includeHidden := targetAccount == c.Account
	type row struct {
		titleID string
		item    ach.CatalogueItem
		hasCat  bool
		unlock  ach.Unlocked
		hasUnl  bool
	}
	var all []row

	if titleID != "" {
		cat, err := p.Ach.GetCatalogue(ctx, achNetwork, titleID, includeHidden)
		if err != nil {
			p.Log.Warn("achievements: catalogue failed", "title", titleID, "err", err)
		}
		unlByID := map[string]ach.Unlocked{}
		for _, tu := range unlocks {
			for _, u := range tu.Unlocks {
				unlByID[u.AchievementID] = u
			}
		}
		seen := map[string]bool{}
		for _, ci := range cat.Items {
			seen[ci.ID] = true
			u, ok := unlByID[ci.ID]
			if unlockedOnly && (!ok || u.UnlockedUnix == 0) {
				continue
			}
			all = append(all, row{titleID: titleID, item: ci, hasCat: true, unlock: u, hasUnl: ok})
		}
		for _, u := range unlByID {
			if seen[u.AchievementID] {
				continue
			}
			if unlockedOnly && u.UnlockedUnix == 0 {
				continue
			}
			all = append(all, row{titleID: titleID, unlock: u, hasUnl: true})
		}
	} else {
		for _, tu := range unlocks {
			tid := tu.NativeID
			if tid == "" {
				tid = tu.Title
			}
			var catByID map[string]ach.CatalogueItem
			if tu.NativeID != "" {
				if cat, err := p.Ach.GetCatalogue(ctx, achNetwork, tu.NativeID, includeHidden); err == nil && len(cat.Items) > 0 {
					catByID = make(map[string]ach.CatalogueItem, len(cat.Items))
					for _, ci := range cat.Items {
						catByID[ci.ID] = ci
					}
				}
			}
			for _, u := range tu.Unlocks {
				if unlockedOnly && u.UnlockedUnix == 0 {
					continue
				}
				ci, ok := catByID[u.AchievementID]
				all = append(all, row{titleID: tid, item: ci, hasCat: ok, unlock: u, hasUnl: true})
			}
		}
	}

	if singleID != "" {
		filtered := all[:0]
		for _, rw := range all {
			id := rw.unlock.AchievementID
			if !rw.hasUnl {
				id = rw.item.ID
			}
			if strings.EqualFold(id, singleID) {
				filtered = append(filtered, rw)
			}
		}
		all = filtered
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].titleID != all[j].titleID {
			return all[i].titleID < all[j].titleID
		}
		if all[i].item.Position != all[j].item.Position {
			return all[i].item.Position < all[j].item.Position
		}
		idi, idj := all[i].item.ID, all[j].item.ID
		if !all[i].hasCat {
			idi = all[i].unlock.AchievementID
		}
		if !all[j].hasCat {
			idj = all[j].unlock.AchievementID
		}
		return idi < idj
	})

	total := len(all)
	if offset > total {
		offset = total
	}
	end := min(offset+maxItems, total)
	page := all[offset:end]

	out := make([]map[string]any, 0, len(page))
	for _, rw := range page {
		id := rw.item.ID
		if id == "" {
			id = rw.unlock.AchievementID
		}
		progress := uint32(0)
		unlockedAt := "0001-01-01T00:00:00Z"
		state := "NotStarted"
		if rw.hasUnl {
			progress = rw.unlock.Progress
			if rw.unlock.UnlockedUnix > 0 {
				state = "Achieved"
				progress = 100
				unlockedAt = time.Unix(rw.unlock.UnlockedUnix, 0).UTC().Format(time.RFC3339)
			} else if progress > 0 {
				state = "InProgress"
			}
		}
		name, desc := rw.item.Name, rw.item.Description
		if rw.item.Hidden && state != "Achieved" {
			name, desc = "", ""
		}
		tidNum, _ := strconv.ParseUint(rw.titleID, 10, 64)
		rewards := []any{}
		if rw.hasCat && rw.item.HasPoints && rw.item.Points > 0 {
			rewards = append(rewards, map[string]any{
				"name": nil, "description": nil, "value": strconv.FormatUint(uint64(rw.item.Points), 10),
				"type": "Gamerscore", "mediaAsset": nil, "valueType": "Int",
			})
		}
		out = append(out, map[string]any{
			"id":                id,
			"serviceConfigId":   scid,
			"name":              name,
			"titleAssociations": []any{map[string]any{"name": p.titleName(rw.titleID), "id": tidNum}},
			"progressState":     state,
			"progression": map[string]any{
				"requirements": []any{map[string]any{
					"id": id, "current": strconv.FormatUint(uint64(progress), 10), "target": "100",
					"operationType": "MAXIMUM", "valueType": "Integer", "ruleParticipationType": "Individual",
				}},
				"timeUnlocked": unlockedAt,
			},
			"mediaAssets":       []any{},
			"platforms":         []string{"NintendoSwitch", "XboxOne"},
			"isSecret":          rw.item.Hidden,
			"description":       desc,
			"lockedDescription": desc,
			"productId":         "",
			"achievementType":   "Persistent",
			"participationType": "Individual",
			"timeWindow":        nil,
			"rewards":           rewards,
			"estimatedTime":     "00:00:00",
			"deeplink":          "",
			"isRevoked":         false,
		})
	}
	var next any
	if end < total {
		next = strconv.Itoa(end)
	}
	p.write(w, http.StatusOK, map[string]any{
		"achievements": out,
		"pagingInfo":   map[string]any{"continuationToken": next, "totalRecords": total},
	})
}

func (p *People) isFriend(ctx context.Context, callerAccount, otherAccount string) bool {
	fs, err := p.Core.ListFriends(ctx, callerAccount)
	if err != nil {
		return false
	}
	for _, f := range fs {
		if f.AccountID == otherAccount {
			return true
		}
	}
	return false
}

func (p *People) gamerscore(ctx context.Context, accountID string) string {
	if p.Ach == nil || accountID == "" {
		return "0"
	}
	ts, err := p.Ach.ListTitles(ctx, accountID, achNetwork)
	if err != nil {
		return "0"
	}
	var sum uint64
	for _, t := range ts {
		sum += uint64(t.PointsEarned)
	}
	return strconv.FormatUint(sum, 10)
}

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func parseTitleIDJSON(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			return strings.TrimSpace(str)
		}
		return ""
	}
	var n uint64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return strconv.FormatUint(n, 10)
	}
	return ""
}
