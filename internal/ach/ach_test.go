package ach

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func grpcFrame(payload []byte) []byte {
	f := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(f[1:5], uint32(len(payload)))
	copy(f[5:], payload)
	return f
}

func TestClientGRPCWire(t *testing.T) {
	const wantKey = "test-achievements-key-0123456789abcdef"
	var gotMethod, gotKey string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.URL.Path
		gotKey = r.Header.Get("x-internal-key")
		raw, _ := io.ReadAll(r.Body)
		if len(raw) < 5 {
			t.Errorf("short grpc frame: %d", len(raw))
		}
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
		var resp pb
		switch r.URL.Path {
		case "/openpak.achievements.v1.Achievements/Unlock":
			resp.str(1, "minecraft")
			var u pb
			u.str(1, "1")
			u.str(2, "default")
			u.varint(3, 1700000000)
			u.varint(4, 100)
			u.str(6, "xbox")
			u.varint(7, 1)
			resp.msg(2, u)
		case "/openpak.achievements.v1.Achievements/ListUnlocks":
			var tu pb
			tu.str(1, "minecraft")
			tu.str(2, "2047319603")
			var u pb
			u.str(1, "1")
			u.varint(3, 1700000000)
			u.varint(4, 100)
			u.str(6, "xbox")
			tu.msg(3, u)
			resp.msg(1, tu)
		case "/openpak.achievements.v1.Achievements/GetCatalogue":
			resp.str(1, "minecraft")
			resp.str(2, "Minecraft")
			var it pb
			it.str(1, "1")
			it.str(4, "Taking Inventory")
			it.str(5, "Open your inventory.")
			it.varint(7, 10)
			resp.msg(4, it)
		case "/openpak.achievements.v1.Achievements/ListTitles":
			var ts pb
			ts.str(1, "minecraft")
			ts.str(2, "Minecraft")
			ts.str(3, "2047319603")
			ts.varint(7, 1)
			ts.varint(9, 10)
			resp.msg(1, ts)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(grpcFrame(resp))
		w.Header().Set("Grpc-Status", "0")
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	c, err := New(srv.URL, wantKey, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	res, err := c.Unlock(ctx, "xbox", "2047319603", "11111111-1111-1111-1111-111111111111", []UnlockItem{
		{AchievementID: "1", UnlockedUnix: 1700000000, Progress: 100},
	})
	if err != nil || gotKey != wantKey || gotMethod != "/openpak.achievements.v1.Achievements/Unlock" {
		t.Fatalf("Unlock: err=%v method=%q key=%q", err, gotMethod, gotKey)
	}
	if len(res) != 1 || res[0].AchievementID != "1" || !res[0].NewlyUnlocked || res[0].Progress != 100 {
		t.Fatalf("Unlock results: %+v", res)
	}

	lu, err := c.ListUnlocks(ctx, "xbox", "2047319603", "11111111-1111-1111-1111-111111111111", true)
	if err != nil || len(lu) != 1 || lu[0].NativeID != "2047319603" || len(lu[0].Unlocks) != 1 {
		t.Fatalf("ListUnlocks: err=%v %+v", err, lu)
	}

	cat, err := c.GetCatalogue(ctx, "xbox", "2047319603", false)
	if err != nil || cat.TitleName != "Minecraft" || len(cat.Items) != 1 || cat.Items[0].Name != "Taking Inventory" || cat.Items[0].Points != 10 {
		t.Fatalf("GetCatalogue: err=%v %+v", err, cat)
	}

	titles, err := c.ListTitles(ctx, "11111111-1111-1111-1111-111111111111", "xbox")
	if err != nil || len(titles) != 1 || titles[0].PointsEarned != 10 {
		t.Fatalf("ListTitles: err=%v %+v", err, titles)
	}
}
