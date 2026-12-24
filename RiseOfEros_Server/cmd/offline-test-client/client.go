package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/offline"
	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const (
	poolID      = "GachaResident"
	unitID      = "ResidentBattlesuitUnit01"
	ticketID    = "gacha_ticket_resident"
	luckID      = "luck_resident"
	maxResponse = 16 << 20
)

type apiClient struct {
	base string
	http *http.Client
}

func newAPI(endpoint, caPath string) (*apiClient, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("服务地址必须是 HTTPS 环回地址，不带路径或参数")
	}
	addr, err := netip.ParseAddr(u.Hostname())
	if err != nil || !addr.IsLoopback() {
		return nil, fmt.Errorf("服务地址必须使用环回 IP，例如 https://127.0.0.1:8443")
	}
	pem, err := os.ReadFile(caPath)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("CA 文件没有可用的 PEM 证书")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	return &apiClient{strings.TrimSuffix(u.String(), "/"), &http.Client{
		Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

type apiStatus int

func (s apiStatus) Error() string { return fmt.Sprintf("服务返回 HTTP %d", s) }

func (c *apiClient) request(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/x-protobuf")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-protobuf")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, apiStatus(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxResponse {
		return nil, fmt.Errorf("响应超过大小上限")
	}
	return data, nil
}

type balance struct{ Tickets, Luck uint64 }
type snapshot struct {
	Cleared   bool
	Stars     uint64
	Pool      balance
	Inventory balance
	Counter   string
	mods      map[int]message
}

func (s snapshot) canDraw() bool { return s.Cleared && s.Pool == s.Inventory && s.Pool.Tickets > 0 }

type reward struct{ ID, Kind, Instance string }
type result struct {
	reward
	Name            string
	Bonus, Revision uint64
	Pool            balance
}

func (c *apiClient) login(ctx context.Context) (snapshot, error) {
	b, err := c.request(ctx, http.MethodGet, "/login", nil)
	if err != nil {
		return snapshot{}, err
	}
	return parseLogin(b)
}

func (c *apiClient) draw(ctx context.Context, counter string) (result, error) {
	b := pbwire.AppendBytes(nil, 1, []byte(poolID))
	b = pbwire.AppendBytes(b, 2, []byte(unitID))
	b = pbwire.AppendBytes(b, 3, []byte(counter))
	resp, err := c.request(ctx, http.MethodPost, "/gacha/play", b)
	if err != nil {
		return result{}, err
	}
	return parseResult(resp)
}

type message []pbwire.Field

func decode(b []byte) message { f, _ := pbwire.Decode(b); return f }
func (m message) raw(n int) []byte {
	for _, f := range m {
		if f.Num == n && f.Wire == 2 {
			return f.Data
		}
	}
	return nil
}
func (m message) one(n int) message { return decode(m.raw(n)) }
func (m message) text(n int) string { return string(m.raw(n)) }
func (m message) num(n int) uint64 {
	for _, f := range m {
		if f.Num == n && f.Wire == 0 {
			return f.Var
		}
	}
	return 0
}
func (m message) many(n int) []message {
	var out []message
	for _, f := range m {
		if f.Num == n && f.Wire == 2 {
			out = append(out, decode(f.Data))
		}
	}
	return out
}
func (m message) named(n int, id string) message {
	for _, row := range m.many(n) {
		if row.text(1) == id {
			return row
		}
	}
	return nil
}
func modules(m message) map[int]message {
	out := make(map[int]message)
	for _, block := range m.many(2) {
		for _, f := range block {
			if f.Wire == 2 {
				out[f.Num] = decode(f.Data)
			}
		}
	}
	return out
}

func resident(m message) (balance, string, error) {
	p := m.named(1, poolID).one(2)
	counter := p.text(10)
	luck, ticket := p.one(9), p.one(11)
	if !strings.HasPrefix(counter, poolID+":") || luck.text(1) != luckID || ticket.text(1) != ticketID {
		return balance{}, "", fmt.Errorf("响应缺少常驻池计数或余额")
	}
	return balance{Tickets: ticket.num(3), Luck: luck.num(3)}, counter, nil
}

func parseLogin(b []byte) (snapshot, error) {
	mods := modules(decode(b).one(2))
	pool, counter, err := resident(mods[6])
	if err != nil {
		return snapshot{}, err
	}
	inv, err := offline.Inventory(b)
	if err != nil {
		return snapshot{}, err
	}
	var available balance
	for _, item := range inv {
		switch item.ID {
		case ticketID:
			available.Tickets = item.Count
		case luckID:
			available.Luck = item.Count
		}
	}
	chapter := mods[11].named(1, "Easy").one(2).named(1, "MainEasy1")
	stage := chapter.named(3, "MainStageEasy0102")
	if stage == nil {
		return snapshot{}, fmt.Errorf("登录回包缺少 1-2 关卡")
	}
	var stars uint64
	for _, star := range stage.many(3) {
		if star.num(1) == 1 {
			stars++
		}
	}
	return snapshot{stage.num(2) == 1 && stage.num(4) == 1, stars, pool, available, counter, mods}, nil
}

func parseResult(b []byte) (result, error) {
	m := decode(b)
	r := result{Revision: m.num(4)}
	for _, row := range m.one(1).one(1).many(1) {
		info := row.one(1).one(1)
		id, kind := info.text(1), info.text(2)
		switch kind {
		case "BattleSuit", "Artifact":
			instance := row.one(2).one(2)
			if r.ID != "" || id == "" || info.num(3) != 1 || instance.text(1) == "" || instance.text(2) != id || instance.text(4) != kind {
				return r, fmt.Errorf("主奖励与装备实例不匹配")
			}
			r.reward = reward{id, kind, instance.text(1)}
		case "Luck":
			if id == luckID {
				r.Bonus += info.num(3)
			}
		}
	}
	if r.ID == "" || r.Bonus != 1 || r.Revision == 0 || m.num(5) != 1 {
		return r, fmt.Errorf("单抽回包缺少主奖励、徽记或修订号")
	}
	pool, _, err := resident(modules(m)[6])
	r.Pool = pool
	return r, err
}

func (s snapshot) owns(r reward) bool {
	module := 5
	if r.Kind == "Artifact" {
		module = 7
	}
	item := s.mods[module].named(1, r.Instance).one(2)
	return item.text(1) == r.Instance && item.text(2) == r.ID && item.text(4) == r.Kind
}

func verifyResult(before, after snapshot, r result) error {
	if !before.canDraw() {
		return fmt.Errorf("提交前快照不可抽卡")
	}
	expected := balance{before.Pool.Tickets - 1, before.Pool.Luck + 1}
	if r.Pool != expected || after.Pool != expected || after.Inventory != expected {
		return fmt.Errorf("抽前、抽后和重登余额未形成预期的券 −1／徽记 +1")
	}
	if !after.owns(r.reward) {
		return fmt.Errorf("重登快照未找到主奖励实例")
	}
	return nil
}
