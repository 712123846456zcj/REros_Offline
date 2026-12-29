package offline

import (
	"bytes"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const passRewardHex = "0a0c506173734576656e74303236"
const passMaxHex = "0a0953686f705f506173731211506167655f506173734576656e743032361a10506173734576656e743032365f457870223050726f647563744e6f6465506173734576656e743032365f457870312d47656d67656d3134302d2d312d2d312d302d31283b"

func passFixture(t *testing.T, paid bool) *Server {
	t.Helper()
	e := pbwire.AppendBytes(nil, 1, []byte(passEvent026))
	e = pbwire.AppendBytes(e, 3, []byte(passEvent026))
	e = pbwire.AppendUvarint(e, 4, 500)
	e = pbwire.AppendUvarint(e, 5, 500)
	e = pbwire.AppendUvarint(e, 6, 1000)
	e = pbwire.AppendUvarint(e, 7, 6000)
	e = pbwire.AppendBytes(e, 10, []byte("preserved missions"))
	if paid {
		e = pbwire.AppendUvarint(e, 9, 1)
	}
	for lv := uint64(1); lv <= 60; lv++ {
		free := uint64(1)
		if lv == 1 {
			free = passRewardable
		}
		state := pbwire.AppendUvarint(nil, 1, free)
		// Even if a paid flag says rewardable, HasPaid must still be true to grant it.
		if lv == 1 {
			state = pbwire.AppendUvarint(state, 2, passRewardable)
		}
		state = pbwire.AppendUvarint(state, 73, 42)
		entry := pbwire.AppendUvarint(nil, 1, lv)
		e = pbwire.AppendBytes(e, 8, pbwire.AppendBytes(entry, 2, state))
	}
	mod := pbwire.AppendBytes(nil, 1, gachaEntry(passEvent026, e))
	mod = pbwire.AppendBytes(mod, 1, gachaEntry("OtherSeason", []byte("unmodified")))
	inv := pbwire.AppendBytes(nil, 1, gachaEntry("gem", itemMsg("gem", "Gem", 10000)))
	inv = pbwire.AppendBytes(inv, 1, gachaEntry("ecoin", itemMsg("ecoin", "Ecoin", 200000)))
	blocks := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 3, inv))
	blocks = pbwire.AppendBytes(blocks, 2, pbwire.AppendBytes(nil, 44, mod))
	_, _, _, check, _ := parseShopBuyRequest(decodePassHex(t, passMaxHex))
	product := pbwire.AppendBytes(nil, 1, []byte(passExpProduct026))
	product = pbwire.AppendBytes(product, 2, itemMsg("gem", "Gem", 140))
	product = pbwire.AppendBytes(product, 6, itemMsg(passExp026, "PassExp", 500))
	product = pbwire.AppendBytes(product, 13, []byte(check))
	page := pbwire.AppendBytes(nil, 1, []byte(passPage026))
	page = pbwire.AppendBytes(page, 4, product)
	s := &Server{loginBody: pbwire.AppendBytes(nil, 2, blocks), stateDir: t.TempDir(), log: slog.New(slog.NewTextHandler(io.Discard, nil)), partialShopsBody: page}
	if err := s.writeLoginStateLocked(s.loginBody); err != nil {
		t.Fatal(err)
	}
	return s
}

func decodePassHex(t *testing.T, raw string) []byte {
	t.Helper()
	b, err := hex.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func passPost(s *Server, path string, body []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set("Nonce", "12345")
	s.Handler().ServeHTTP(w, r)
	return w
}

func checkPass(t *testing.T, login []byte, exp uint64, lv uint64, free, paid uint64) {
	t.Helper()
	p, err := readPassSnapshot(login)
	if err != nil {
		t.Fatal(err)
	}
	if missionValue(p.event, 4) != exp || missionValue(p.event, 6) != 1000 || missionValue(p.event, 7) != 6000 || string(gachaBytes(encodeFields(p.event), 10)) != "preserved missions" || string(gachaBytes(p.events[1].Data, 2)) != "unmodified" {
		t.Fatal("incorrect exp or adjacent state lost")
	}
	found := false
	if err := p.changeRewards(func(level uint64, state []pbwire.Field) []pbwire.Field {
		if lv == level {
			found = true
			if missionValue(state, 1) != free || missionValue(state, 2) != paid || missionValue(state, 73) != 42 {
				t.Errorf("level %d unexpected state: %v", level, state)
			}
		}
		return nil
	}); err != nil || !found {
		t.Fatalf("reward status missing: %v", err)
	}
}

func TestPassFreeRewardCapturedRequest(t *testing.T) {
	for _, paid := range []bool{false, true} {
		name := "free"
		if paid {
			name = "both"
		}
		t.Run(name, func(t *testing.T) {
			s := passFixture(t, paid)
			req := decodePassHex(t, passRewardHex)
			w := passPost(s, "/player/pass/reward", req)
			want, paidStatus := uint64(2), uint64(passRewardable)
			if paid {
				want, paidStatus = 4, passRewarded
			}
			if w.Code != 200 || protoVarintField(w.Body.Bytes(), 4) != 12346 || invCount(t, s.loginBody, "stamina_can_2") != want {
				t.Fatalf("first claim: HTTP %d, balance %d", w.Code, invCount(t, s.loginBody, "stamina_can_2"))
			}
			checkPass(t, s.loginBody, 500, 1, passRewarded, paidStatus)
			checkPass(t, s.loginBody, 500, 2, 1, 0)
			stored, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
			if err != nil || !bytes.Equal(s.loginBody, stored) {
				t.Fatalf("not persisted: %v", err)
			}
			s.loginBody, s.rev = stored, 0
			w = passPost(s, "/player/pass/reward", req)
			if w.Code != 200 || gachaBytes(w.Body.Bytes(), 1) != nil || !bytes.Equal(s.loginBody, stored) {
				t.Fatalf("duplicate issued rewards or wrote state: %d", w.Code)
			}
		})
	}
}

func TestPassMaxCapturedRequest(t *testing.T) {
	s := passFixture(t, false)
	req := decodePassHex(t, passMaxHex)
	for _, test := range []struct {
		name   string
		count  uint64
		status int
	}{{"over cap", 60, 409}, {"overflow", ^uint64(0), 400}} {
		t.Run(test.name, func(t *testing.T) {
			orig := s.loginBody
			a, b, c, d, _ := parseShopBuyRequest(req)
			w := passPost(s, "/shop/buy", shopBuyReq(a, b, c, d, test.count))
			if w.Code != test.status || !bytes.Equal(orig, s.loginBody) {
				t.Fatalf("unexpected purchase: HTTP %d, %s", w.Code, w.Body)
			}
		})
	}
	w := passPost(s, "/shop/buy", req)
	if w.Code != 200 || invCount(t, s.loginBody, "gem") != 1740 || invCount(t, s.loginBody, passExp026) != 0 || protoVarintField(w.Body.Bytes(), 4) != 12346 {
		t.Fatalf("max failed: HTTP %d gem %d", w.Code, invCount(t, s.loginBody, "gem"))
	}
	hasPassDelta := false
	for _, f := range mustFields(w.Body.Bytes()) {
		if f.Num == 2 && gachaBytes(f.Data, 44) != nil {
			hasPassDelta = true
		}
	}
	if !hasPassDelta {
		t.Fatal("missing pass delta")
	}
	checkPass(t, s.loginBody, 30000, 60, passRewardable, 0)
	checkPass(t, s.loginBody, 30000, 1, passRewardable, passRewardable)
	orig := s.loginBody
	if w = passPost(s, "/shop/buy", req); w.Code != 409 || !bytes.Equal(orig, s.loginBody) {
		t.Fatal("purchase above max changed state")
	}
}

func TestPassLegacyExperienceRecovery(t *testing.T) {
	s := passFixture(t, true)
	legacy, _, err := GiveItem(s.loginBody, passExp026, "PassExp", 29500)
	if err != nil {
		t.Fatal(err)
	}
	updated, n, err := recoverPassExperience(legacy)
	if err != nil || n != 29500 || invCount(t, updated, passExp026) != 0 || invCount(t, updated, "gem") != 10000 || invCount(t, updated, "ecoin") != 200000 {
		t.Fatalf("wrong recovery: moved=%d err=%v", n, err)
	}
	checkPass(t, updated, 30000, 60, passRewardable, passRewardable)
	again, n, err := recoverPassExperience(updated)
	if err != nil || n != 0 || !bytes.Equal(again, updated) {
		t.Fatal("recovery was not idempotent")
	}
}

func TestPassStoreFailureDoesNotGrantOrCharge(t *testing.T) {
	s := passFixture(t, false)
	original := s.loginBody
	s.stateDir = filepath.Join(s.stateDir, "login.proto", "must-be-directory")
	for path, raw := range map[string]string{"/player/pass/reward": passRewardHex, "/shop/buy": passMaxHex} {
		w := passPost(s, path, decodePassHex(t, raw))
		if w.Code != 500 || !bytes.Equal(original, s.loginBody) || s.rev != 0 {
			t.Fatalf("failed %s mutated state (HTTP %d)", path, w.Code)
		}
	}
}

func TestPassClaimRejectsUnknownEventAndMalformedBody(t *testing.T) {
	s := passFixture(t, false)
	original := s.loginBody
	for _, tc := range []struct {
		body []byte
		code int
	}{{[]byte{0x0a, 0x0c}, 400}, {[]byte{0x0a, 0x01, 'x'}, 404}, {nil, 400}} {
		if w := passPost(s, "/player/pass/reward", tc.body); w.Code != tc.code || !bytes.Equal(original, s.loginBody) {
			t.Fatalf("bad claim got %d want %d", w.Code, tc.code)
		}
	}
}
