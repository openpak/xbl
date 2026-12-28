// Package ach is a dependency-free gRPC client for OpenPak's neutral
// achievements service (openpak.achievements.v1.Achievements), speaking the
// gRPC wire format over cleartext HTTP/2 just like internal/core.
package ach

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const servicePrefix = "/openpak.achievements.v1.Achievements/"

// Client talks to openpak-achievements over gRPC (HTTP/2).
type Client struct {
	base    string
	key     string
	http    *http.Client
	Timeout time.Duration
}

// New builds a client for openpak-achievements (e.g. "openpak-achievements:20221"
// or "http://openpak-achievements:20221"). key is sent as x-internal-key metadata.
func New(addr, key string, hc *http.Client) (*Client, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, errors.New("achievements address is required")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("achievements address must be host:port or http(s)://host:port, got %q", addr)
	}
	if key == "" {
		return nil, errors.New("achievements internal key is required")
	}
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Protocols = new(http.Protocols)
		tr.Protocols.SetHTTP2(true)
		tr.Protocols.SetUnencryptedHTTP2(true)
		hc = &http.Client{Transport: tr}
	}
	return &Client{base: strings.TrimRight(addr, "/"), key: key, http: hc}, nil
}

// UnlockItem is one unlock or progress update to send.
type UnlockItem struct {
	AchievementID string
	UnlockedUnix  int64
	Progress      uint32
	Grade         string
	GroupID       string
}

// Unlocked is one stored unlock or progress row returned by the service.
type Unlocked struct {
	AchievementID string
	GroupID       string
	UnlockedUnix  int64
	Progress      uint32
	Grade         string
	Network       string
	NewlyUnlocked bool
}

// TitleUnlocks groups one title's unlock rows.
type TitleUnlocks struct {
	Title    string
	NativeID string
	Unlocks  []Unlocked
}

// CatalogueItem is one achievement definition in the title's catalogue.
type CatalogueItem struct {
	ID             string
	GroupID        string
	Kind           string
	Name           string
	Description    string
	Grade          string
	Points         uint32
	HasPoints      bool
	Hidden         bool
	Image          string
	ProgressTarget uint32
	Position       uint32
}

// Catalogue is a title's stored achievement definitions.
type Catalogue struct {
	Title     string
	TitleName string
	Items     []CatalogueItem
}

// TitleSummary is one title row from ListTitles.
type TitleSummary struct {
	Title          string
	TitleName      string
	NativeID       string
	FirstSeenUnix  int64
	LastPlayedUnix int64
	Unlocked       uint32
	Total          uint32
	PointsEarned   uint32
	PointsTotal    uint32
}

// Unlock records unlocks/progress for one account on (network, title).
func (c *Client) Unlock(ctx context.Context, network, title, account string, items []UnlockItem) ([]Unlocked, error) {
	if c == nil || len(items) == 0 {
		return nil, nil
	}
	var req pb
	req.msg(1, encodeRef(network, title))
	req.str(2, account)
	for _, it := range items {
		var u pb
		u.str(1, it.AchievementID)
		u.varint(2, uint64(it.UnlockedUnix))
		u.varint(3, uint64(it.Progress))
		u.str(4, it.Grade)
		u.str(5, it.GroupID)
		req.msg(3, u)
	}
	resp, err := c.call(ctx, "Unlock", req)
	if err != nil {
		return nil, err
	}
	rows, err := repeated(resp, 2)
	if err != nil {
		return nil, err
	}
	out := make([]Unlocked, 0, len(rows))
	for _, raw := range rows {
		out = append(out, parseUnlocked(raw))
	}
	return out, nil
}

// ListUnlocks lists an account's unlock/progress rows on network (and optional title).
func (c *Client) ListUnlocks(ctx context.Context, network, title, account string, includeProgress bool) ([]TitleUnlocks, error) {
	if c == nil {
		return nil, nil
	}
	var req pb
	req.msg(1, encodeRef(network, title))
	req.str(2, account)
	if includeProgress {
		req.varint(4, 1)
	}
	resp, err := c.call(ctx, "ListUnlocks", req)
	if err != nil {
		return nil, err
	}
	ts, err := repeated(resp, 1)
	if err != nil {
		return nil, err
	}
	out := make([]TitleUnlocks, 0, len(ts))
	for _, raw := range ts {
		f := parseFields(raw)
		tu := TitleUnlocks{Title: f.str(1), NativeID: f.str(2)}
		rows, err := repeated(raw, 3)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			tu.Unlocks = append(tu.Unlocks, parseUnlocked(r))
		}
		out = append(out, tu)
	}
	return out, nil
}

// GetCatalogue fetches the catalogue for (network, title). An unknown title returns an empty Catalogue.
func (c *Client) GetCatalogue(ctx context.Context, network, title string, includeHidden bool) (Catalogue, error) {
	if c == nil {
		return Catalogue{}, nil
	}
	var req pb
	req.msg(1, encodeRef(network, title))
	if includeHidden {
		req.varint(3, 1)
	}
	resp, err := c.call(ctx, "GetCatalogue", req)
	if err != nil {
		var ge *Error
		if errors.As(err, &ge) && ge.Code == 5 { // NotFound
			return Catalogue{}, nil
		}
		return Catalogue{}, err
	}
	f := parseFields(resp)
	cat := Catalogue{Title: f.str(1), TitleName: f.str(2)}
	rows, err := repeated(resp, 4)
	if err != nil {
		return Catalogue{}, err
	}
	for _, raw := range rows {
		rf := parseFields(raw)
		pts, hasPts := rf.n[7]
		cat.Items = append(cat.Items, CatalogueItem{
			ID:             rf.str(1),
			GroupID:        rf.str(2),
			Kind:           rf.str(3),
			Name:           rf.str(4),
			Description:    rf.str(5),
			Grade:          rf.str(6),
			Points:         uint32(pts),
			HasPoints:      hasPts,
			Hidden:         rf.num(8) != 0,
			Image:          rf.str(9),
			ProgressTarget: uint32(rf.num(10)),
			Position:       uint32(rf.num(11)),
		})
	}
	return cat, nil
}

// ListTitles returns every title with unlock or play history for account on network.
func (c *Client) ListTitles(ctx context.Context, account, network string) ([]TitleSummary, error) {
	if c == nil {
		return nil, nil
	}
	var req pb
	req.str(1, account)
	req.str(2, network)
	resp, err := c.call(ctx, "ListTitles", req)
	if err != nil {
		return nil, err
	}
	rows, err := repeated(resp, 1)
	if err != nil {
		return nil, err
	}
	out := make([]TitleSummary, 0, len(rows))
	for _, raw := range rows {
		f := parseFields(raw)
		out = append(out, TitleSummary{
			Title:          f.str(1),
			TitleName:      f.str(2),
			NativeID:       f.str(3),
			FirstSeenUnix:  int64(f.num(4)),
			LastPlayedUnix: int64(f.num(5)),
			Unlocked:       uint32(f.num(7)),
			Total:          uint32(f.num(8)),
			PointsEarned:   uint32(f.num(9)),
			PointsTotal:    uint32(f.num(10)),
		})
	}
	return out, nil
}

// Error is a non-OK gRPC status from achievements.
type Error struct {
	Code    int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("achievements: grpc status %d: %s", e.Code, e.Message)
}

func (c *Client) call(ctx context.Context, method string, payload []byte) ([]byte, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	frame := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(payload)))
	copy(frame[5:], payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+servicePrefix+method, bytes.NewReader(frame))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	req.Header.Set("x-internal-key", c.key)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	st, msg := resp.Trailer.Get("Grpc-Status"), resp.Trailer.Get("Grpc-Message")
	if st == "" {
		st, msg = resp.Header.Get("Grpc-Status"), resp.Header.Get("Grpc-Message")
	}
	if st == "" {
		return nil, errors.New("achievements: response without grpc-status")
	}
	code, err := strconv.Atoi(st)
	if err != nil {
		return nil, errors.New("achievements: bad grpc-status")
	}
	if code != 0 {
		return nil, &Error{Code: code, Message: msg}
	}
	if len(body) < 5 || body[0] != 0 {
		return nil, errors.New("achievements: bad message frame")
	}
	if n := binary.BigEndian.Uint32(body[1:5]); int(n) != len(body)-5 {
		return nil, errors.New("achievements: bad message length")
	}
	return body[5:], nil
}

func encodeRef(network, title string) pb {
	var r pb
	r.str(1, network)
	r.str(2, title)
	return r
}

func parseUnlocked(raw []byte) Unlocked {
	f := parseFields(raw)
	return Unlocked{
		AchievementID: f.str(1),
		GroupID:       f.str(2),
		UnlockedUnix:  int64(f.num(3)),
		Progress:      uint32(f.num(4)),
		Grade:         f.str(5),
		Network:       f.str(6),
		NewlyUnlocked: f.num(7) != 0,
	}
}

type pb []byte

func (p *pb) str(field int, s string) {
	if s == "" {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3|2)
	*p = binary.AppendUvarint(*p, uint64(len(s)))
	*p = append(*p, s...)
}

func (p *pb) msg(field int, b []byte) {
	if len(b) == 0 {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3|2)
	*p = binary.AppendUvarint(*p, uint64(len(b)))
	*p = append(*p, b...)
}

func (p *pb) varint(field int, v uint64) {
	if v == 0 {
		return
	}
	*p = binary.AppendUvarint(*p, uint64(field)<<3)
	*p = binary.AppendUvarint(*p, v)
}

type fields struct {
	s map[int]string
	n map[int]uint64
}

func (f fields) str(i int) string { return f.s[i] }
func (f fields) num(i int) uint64 { return f.n[i] }

func parseFields(b []byte) fields {
	f := fields{s: map[int]string{}, n: map[int]uint64{}}
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			break
		}
		b = b[n:]
		field := int(tag >> 3)
		switch tag & 7 {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return f
			}
			f.n[field] = v
			b = b[n:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				return f
			}
			f.s[field] = string(b[n : n+int(l)])
			b = b[n+int(l):]
		case 1:
			if len(b) < 8 {
				return f
			}
			b = b[8:]
		case 5:
			if len(b) < 4 {
				return f
			}
			b = b[4:]
		default:
			return f
		}
	}
	return f
}

func repeated(b []byte, want int) ([][]byte, error) {
	var out [][]byte
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 || tag>>3 == 0 {
			return nil, errors.New("achievements: malformed response")
		}
		b = b[n:]
		switch tag & 7 {
		case 0:
			if _, n = binary.Uvarint(b); n <= 0 {
				return nil, errors.New("achievements: malformed varint")
			}
			b = b[n:]
		case 1, 5:
			size := 8
			if tag&7 == 5 {
				size = 4
			}
			if len(b) < size {
				return nil, errors.New("achievements: truncated field")
			}
			b = b[size:]
		case 2:
			size, n := binary.Uvarint(b)
			if n <= 0 || size > uint64(len(b)-n) {
				return nil, errors.New("achievements: truncated message")
			}
			if int(tag>>3) == want {
				out = append(out, b[n:n+int(size)])
			}
			b = b[n+int(size):]
		default:
			return nil, errors.New("achievements: unsupported wire type")
		}
	}
	return out, nil
}
