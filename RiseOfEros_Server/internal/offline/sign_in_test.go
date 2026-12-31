package offline

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func signInTestServer(t *testing.T, login []byte) *Server {
	t.Helper()
	return &Server{
		stateDir:  t.TempDir(),
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		loginBody: login,
	}
}

func signInTestRecords(t *testing.T, login []byte) []signInRecord {
	t.Helper()
	block := loginModuleBlock(login, signInModule)
	if len(block) == 0 {
		t.Fatal("sign-in module missing")
	}
	wrapper, err := pbwire.Decode(block)
	if err != nil || len(wrapper) == 0 {
		t.Fatalf("decode wrapper: %v", err)
	}
	_, records, err := signInModuleRecords(wrapper[0].Data)
	if err != nil {
		t.Fatalf("decode sign-in module: %v", err)
	}
	return records
}

func TestSignInProjectionAndDailySign(t *testing.T) {
	raw := rawReplayLogin(t)
	login, _, err := applyPermanentActivityTimes(raw)
	if err != nil {
		t.Fatalf("permanent times: %v", err)
	}
	now := time.Date(2026, 12, 31, 3, 30, 0, 0, signInZone)
	partial, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", "player_partial_sign_in.proto"))
	if err != nil {
		t.Skipf("replay partial missing: %v", err)
	}
	projected, err := projectSignInPartial(partial, login, now)
	if err != nil {
		t.Fatalf("project partial: %v", err)
	}
	if len(projected) == 0 {
		t.Fatal("empty projected partial")
	}

	invBefore, err := Inventory(login)
	if err != nil {
		t.Fatal(err)
	}
	countOf := func(items []InvItem, id string) uint64 {
		var n uint64
		for _, it := range items {
			if it.ID == id {
				n += it.Count
			}
		}
		return n
	}
	s := signInTestServer(t, login)
	delta, status, err := s.commitSignInLocked(now)
	if err != nil || status != 200 {
		t.Fatalf("commit sign: status=%d err=%v", status, err)
	}
	invAfter, err := Inventory(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	// 首日奖励：SignIn2612 skipticket×10、SignIn26Xmas gem×50?、SignInEvent052 gold×30000。
	if got := countOf(invAfter, "skipticket"); got < countOf(invBefore, "skipticket")+10 {
		t.Fatalf("skipticket not granted: before=%d after=%d", countOf(invBefore, "skipticket"), got)
	}
	if got := countOf(invAfter, "gold"); got < countOf(invBefore, "gold")+30000 {
		t.Fatalf("gold not granted: before=%d after=%d", countOf(invBefore, "gold"), got)
	}
	// 3 个活动各一条签到事件 (#1 -> #4 -> #2 signinId)
	top, err := pbwire.Decode(delta)
	if err != nil {
		t.Fatalf("decode delta: %v", err)
	}
	events := 0
	for _, f := range top {
		if f.Num == 1 && f.Wire == 2 {
			events++
		}
	}
	if events != 3 {
		t.Fatalf("sign-in events = %d, want 3", events)
	}
	for _, rec := range signInTestRecords(t, s.loginBody) {
		if rec.signCount != 1 {
			t.Fatalf("%s sign count = %d, want 1", rec.displayID(), rec.signCount)
		}
		if rec.lastSigned != uint64(now.Unix()) {
			t.Fatalf("%s last signed = %d, want %d", rec.displayID(), rec.lastSigned, now.Unix())
		}
		if rec.expected == 0 {
			t.Fatalf("%s expected not set", rec.displayID())
		}
	}
	// 当天重复签到幂等：不再产生事件。
	delta2, status, err := s.commitSignInLocked(now)
	if err != nil || status != 200 {
		t.Fatalf("repeat sign: status=%d err=%v", status, err)
	}
	top2, _ := pbwire.Decode(delta2)
	for _, f := range top2 {
		if f.Num == 1 && f.Wire == 2 {
			t.Fatal("repeat sign-in should not emit reward event")
		}
	}
}

func TestSignInResignConsumesPayment(t *testing.T) {
	raw := rawReplayLogin(t)
	login, _, err := applyPermanentActivityTimes(raw)
	if err != nil {
		t.Fatalf("permanent times: %v", err)
	}
	now := time.Date(2026, 12, 31, 3, 30, 0, 0, signInZone)
	s := signInTestServer(t, login)
	if _, status, err := s.commitSignInLocked(now); err != nil || status != 200 {
		t.Fatalf("initial sign: status=%d err=%v", status, err)
	}
	before := signInTestRecords(t, s.loginBody)
	var target signInRecord
	for _, rec := range before {
		if rec.displayID() == "SignIn2612" {
			target = rec
		}
	}
	if target.displayID() == "" || !target.resignable || !target.hasPayment {
		t.Fatal("SignIn2612 resign data missing")
	}
	invBefore, err := Inventory(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	var gemBefore uint64
	for _, it := range invBefore {
		if it.ID == target.payment.ID {
			gemBefore += it.Count
		}
	}
	if gemBefore < target.payment.Count {
		t.Fatalf("fixture gem insufficient: %d", gemBefore)
	}
	body := pbwire.AppendBytes(nil, 1, []byte("SignIn2612"))
	id, err := parseSignInResignRequest(body)
	if err != nil || id != "SignIn2612" {
		t.Fatalf("parse resign request id=%q err=%v", id, err)
	}
	delta, status, err := s.commitSignInResignLocked(id, now)
	if err != nil || status != 200 {
		t.Fatalf("resign: status=%d err=%v", status, err)
	}
	if len(delta) == 0 {
		t.Fatal("empty resign delta")
	}
	after := signInTestRecords(t, s.loginBody)
	for _, rec := range after {
		if rec.displayID() == "SignIn2612" {
			if rec.signCount != target.signCount+1 {
				t.Fatalf("sign count = %d, want %d", rec.signCount, target.signCount+1)
			}
			if rec.lastSigned != target.lastSigned {
				t.Fatalf("resign changed lastSigned: %d -> %d", target.lastSigned, rec.lastSigned)
			}
		}
	}
	invAfter, err := Inventory(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	var gemAfter uint64
	for _, it := range invAfter {
		if it.ID == target.payment.ID {
			gemAfter += it.Count
		}
	}

	var rewardSame, rewardOther uint64
	reward := target.rewards[target.signCount]
	if reward.ID == target.payment.ID {
		rewardSame = reward.Count
	} else {
		rewardOther = reward.Count
	}
	if gemAfter+target.payment.Count != gemBefore+rewardSame {
		t.Fatalf("gem after resign = %d, before = %d, cost = %d, rewardSame = %d", gemAfter, gemBefore, target.payment.Count, rewardSame)
	}
	if rewardOther > 0 {
		var got uint64
		for _, it := range invAfter {
			if it.ID == reward.ID {
				got = it.Count
			}
		}
		var had uint64
		for _, it := range invBefore {
			if it.ID == reward.ID {
				had = it.Count
			}
		}
		if got != had+rewardOther {
			t.Fatalf("reward %s after = %d, before = %d, gain = %d", reward.ID, got, had, rewardOther)
		}
	}
}
