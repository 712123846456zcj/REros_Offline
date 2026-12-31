package offline

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func replayForProgress(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "data", "replay", name+".proto"))
	if err != nil {
		t.Skip(err)
	}
	return raw
}

func assertSavedProgress(t *testing.T, s *Server) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto"))
	if err != nil || !bytes.Equal(raw, s.loginBody) {
		t.Fatalf("save mismatch: %v", err)
	}
}

func TestMainStarsRedeemAndSelection(t *testing.T) {
	s := stageFixtureServer(t)
	s.partialBody = replayForProgress(t, "player_partial")
	s.stageStars = map[string]int{"MainStagePrequel0101": 3}
	for i := 2; i <= 8; i++ {
		s.stageStars[fmt.Sprintf("MainStageEasy01%02d", i)] = 3
	}
	for i := 1; i <= 10; i++ {
		s.stageStars[fmt.Sprintf("MainStageEasy02%02d", i)] = 3
	}
	const path = "/main_campaign/redeem_star"
	packed := func(stars ...byte) []byte {
		return pbwire.AppendBytes(pbwire.AppendBytes(nil, 1, []byte("MainEasy2")), 2, stars)
	}
	before := s.loginBody
	dailyCall(t, s, "POST", path, packed(12, 36), 409)
	dailyCall(t, s, "POST", path, packed(12, 12), 400)
	dailyCall(t, s, "POST", path, packed(12, 0x80), 400)
	dailyCall(t, s, "POST", path, packed(9), 400)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("partial credit for invalid claim")
	}
	delta := dailyCall(t, s, "POST", path, packed(12, 24), 200)
	for _, mod := range []int{3, 11} {
		if !bytes.Equal(mustDeltaModule(t, delta, mod), loginModuleBlock(s.loginBody, mod)) {
			t.Fatal("delta", mod)
		}
	}
	if itemCountOf(t, s.loginBody, "gold") != itemCountOf(t, before, "gold")+35000 || itemCountOf(t, s.loginBody, "gem") != itemCountOf(t, before, "gem")+100 {
		t.Fatal("chapter 2 reward")
	}
	after := s.loginBody
	dailyCall(t, s, "POST", path, packed(12), 409)
	if !bytes.Equal(after, s.loginBody) {
		t.Fatal("duplicate star claim")
	}
	for _, hex := range []string{"0a094d61696e456173793112011b", "0a0c4d61696e5072657175656c31120103"} {
		dailyCall(t, s, "POST", path, decodePassHex(t, hex), 200)
	}
	if itemCountOf(t, s.loginBody, "gacha_ticket_resident") != itemCountOf(t, before, "gacha_ticket_resident")+3 || itemCountOf(t, s.loginBody, "gold") != itemCountOf(t, after, "gold")+10000 {
		t.Fatal("captured claims")
	}
	partial := dailyCall(t, s, "GET", "/player/partial?proj=main_campaign", nil, 200)
	found := false
	rewriteMainChapters(gachaBytes(mustDeltaModule(t, partial, 11), 11), func(ch []byte) ([]byte, bool) {
		if protoStringField(ch, 1) == "MainEasy2" {
			found = true
			if stageVar(ch, 5) != 30 {
				t.Fatal("expected 30/36", stageVar(ch, 5))
			}
			for _, r := range stageProjectionChildren(t, ch, 4) {
				if (stageVar(r, 2) == 1) != (stageVar(r, 1) <= 24) {
					t.Fatal("lost or invented star claim")
				}
			}
		}
		return ch, false
	})
	if !found {
		t.Fatal("missing chapter")
	}
	s.stageStars["MainStageEasy0211"] = 3
	s.stageStars["MainStageEasy0212"] = 3
	dailyCall(t, s, "POST", path, pbwire.AppendUvarint(pbwire.AppendBytes(nil, 1, []byte("MainEasy2")), 2, 36), 200)
	assertSavedProgress(t, s)
}

func TestEquipmentUpgradeCaptured(t *testing.T) {
	s := gachaFixture(t)
	uid := suitEquipAppend(t, s, "equip_earrings_ironwall2set_T4_LGD")
	rewriteEquipmentCustomData(t, s, uid, func(kv map[string]string) { kv["BattleSuitId"] = "suit_Lynn_8"; kv["Liked"] = "true" })
	path := "/player/equipment/" + uid + "/upgrade"
	req := decodePassHex(t, "10011a2a0a0b6578705f65717569705f32120c45717569706d656e744578701801220b6578705f65717569705f32")
	seedGrantItem(t, s, "gold", "Gold", 100000)
	seedGrantItem(t, s, "exp_equip_2", "EquipmentExp", 2)
	before := s.loginBody
	dailyCall(t, s, "POST", path, pbwire.AppendBytes(bytes.Clone(req), 3, itemMsg("bad", "Equipment", 1)), 400)
	dailyCall(t, s, "POST", path, pbwire.AppendBytes(bytes.Clone(req), 3, itemMsg("exp_equip_2", "EquipmentExp", 100000)), 409)
	dailyCall(t, s, "POST", path, pbwire.AppendUvarint(bytes.Clone(req), 1, 5), 409)
	if !bytes.Equal(before, s.loginBody) {
		t.Fatal("bad request spent materials")
	}
	d := dailyCall(t, s, "POST", path, req, 200)
	for _, mod := range []int{3, 8} {
		if !bytes.Equal(mustDeltaModule(t, d, mod), loginModuleBlock(s.loginBody, mod)) {
			t.Fatal("delta", mod)
		}
	}
	if itemCountOf(t, s.loginBody, "gold")+6000 != itemCountOf(t, before, "gold") || itemCountOf(t, s.loginBody, "exp_equip_2")+1 != itemCountOf(t, before, "exp_equip_2") {
		t.Fatal("wrong equipment cost")
	}
	want := itemCustomDataMap(equipStateOf(t, before, uid))
	want["Level"] = "5"
	want["Exp"] = "1070"
	got := itemCustomDataMap(equipStateOf(t, s.loginBody, uid))
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %s want %s", k, got[k], v)
		}
	}
	after := s.loginBody
	dailyCall(t, s, "POST", path, req, 409)
	if !bytes.Equal(after, s.loginBody) {
		t.Fatal("stale request charged")
	}
	req = pbwire.AppendUvarint(pbwire.AppendUvarint(nil, 1, 1070), 2, 5)
	req = pbwire.AppendBytes(req, 3, itemMsg("exp_equip_2", "EquipmentExp", 1))
	dailyCall(t, s, "POST", path, req, 200)
	assertSavedProgress(t, s)
}

func TestOfflineStarterRewardsAndPremium(t *testing.T) {
	s := shopFixture(t)
	if err := s.configureOfflinePacks(packExample); err != nil {
		t.Fatal(err)
	}
	s.sdkPlayerJSON = testOfflineAccountServer(t).sdkPlayerJSON
	s.offlineStarterLogin = replayForProgress(t, "login_initial")
	if _, err := s.registerOfflineAccountLocked("playtest", "sandbox-only", "fresh"); err != nil {
		t.Fatal(err)
	}
	check := func(state uint64) {
		p, err := readPassSnapshot(s.loginBody)
		if err != nil {
			t.Fatal(err)
		}
		if missionValue(p.event, 9) != 1 || missionValue(p.event, 4) != 30000 {
			t.Fatal("pass not premium or not max")
		}
		levels := 0
		err = p.changeRewards(func(lv uint64, r []pbwire.Field) []pbwire.Field {
			levels++
			if (pass026Levels[lv-1].free.Count > 0 && missionValue(r, 1) != state) || (pass026Levels[lv-1].paid.Count > 0 && missionValue(r, 2) != state) {
				t.Fatalf("level %d: %v", lv, r)
			}
			return nil
		})
		if err != nil || levels != 60 {
			t.Fatal(levels, err)
		}
	}
	check(passRewardable)
	for id, n := range map[string]uint64{"diamond": 10000, "gem": 10030, "gold": 102500} {
		if got := itemCountOf(t, s.loginBody, id); got != n {
			t.Fatalf("%s = %d", id, got)
		}
	}
	for _, name := range []string{"stage_easy0101", "gacha_play", "gacha_play2"} {
		d := s.projectTutorialDelta(replayForProgress(t, name))
		if !bytes.Equal(mustDeltaModule(t, d, 44), loginModuleBlock(s.loginBody, 44)) {
			t.Fatal("pass or catalog rollback:", name)
		}
		inv := mustDeltaModule(t, d, 3)
		if !bytes.Contains(inv, []byte("diamond")) {
			t.Fatal("starter items missing")
		}
	}
	d := dailyCall(t, s, "POST", "/player/pass/reward", decodePassHex(t, passRewardHex), 200)
	mustDeltaModule(t, d, 3)
	mustDeltaModule(t, d, 44)
	check(passRewarded)
	inventory := loginModuleBlock(s.loginBody, 3)
	if _, err := s.registerOfflineAccountLocked("playtest2", "sandbox-only", "other"); err != nil {
		t.Fatal(err)
	}
	check(passRewardable)
	if _, err := s.loginOfflineAccountLocked("playtest", "sandbox-only"); err != nil {
		t.Fatal(err)
	}
	check(passRewarded)
	dailyCall(t, s, "POST", "/player/pass/reward", decodePassHex(t, passRewardHex), 200)
	if !bytes.Equal(inventory, loginModuleBlock(s.loginBody, 3)) {
		t.Fatal("relogin or duplicate claim granted items")
	}
}

func TestResidentPackBoxesLeaveResourceShopUnchanged(t *testing.T) {
	s := shopFixture(t)
	base := s.partialShopsBody
	resourceBefore := findShopPageBody(base, "Page_IAP")
	if err := s.configureOfflinePacks(packExample); err != nil {
		t.Fatal(err)
	}
	seedGrantItem(t, s, "diamond", "Diamond", 50000)
	login := dailyCall(t, s, "POST", "/login", nil, 200)
	shop := dailyCall(t, s, "GET", "/player/partial?proj=shops", nil, 200)
	resident := findShopPageBody(shop, "Page_PPack_ResidentGlobal")
	if resident == nil || !bytes.Contains(login, s.localPackEntry) || !bytes.Contains(shop, s.localPackEntry) || !bytes.Equal(shopPageWithoutTimes(t, resourceBefore), shopPageWithoutTimes(t, findShopPageBody(shop, "Page_IAP"))) || !bytes.Equal(shopPageWithoutTimes(t, findShopPageBody(base, "Page_Gem")), shopPageWithoutTimes(t, findShopPageBody(shop, "Page_Gem"))) {
		t.Fatal("resident/resource shop projection")
	}
	voucherCosts := resourceVoucherCosts(base)
	boxes := 0
	for _, c := range parseShopCommodities(resident) {
		if !strings.HasPrefix(c.ID, localPackPrefix) || c.Reward.Kind == "ProductNode" {
			continue
		}
		boxes++
		if c.Cost.ID != "diamond" || c.Cost.Kind != "Diamond" || c.Cost.Count == 0 || c.Check == "" {
			t.Fatal(c.ID)
		}
		if c.Reward.Kind == "GiftBox" && (!s.giftboxes[c.Reward.ID].clientDefined || s.giftboxes[c.Reward.ID].shopAuto || len(s.giftboxes[c.Reward.ID].rewards) == 0) {
			t.Fatal("invalid gift box", c.ID)
		}
		if c.Reward.Kind == "VoucherBattleSuit" && !voucherCosts[c.Reward.ID] {
			t.Fatal("missing voucher page", c.ID)
		}
		before := s.loginBody
		if _, status, _ := s.commitShopBuyLocked(shopBuyReq(resourceShop, "Page_PPack_ResidentGlobal", c.ID, c.Check, 1), 1); status != 400 {
			t.Fatal("wrong store accepted", c.ID)
		}
		if _, status, err := s.commitShopBuyLocked(shopBuyReq(localPackShop, "Page_PPack_ResidentGlobal", c.ID, c.Check, 1), 1); status != 200 || err != nil {
			t.Fatal(c.ID, status, err)
		}
		for _, r := range c.grantItems() {
			if itemCountOf(t, s.loginBody, r.ID) != itemCountOf(t, before, r.ID)+r.Count {
				t.Fatal("reward", c.ID)
			}
		}
		if itemCountOf(t, s.loginBody, "diamond")+c.Cost.Count != itemCountOf(t, before, "diamond") {
			t.Fatal("debit", c.ID)
		}
	}
	if boxes != 70 || bytes.Count(shop, []byte(localPackPrefix)) != 137 {
		t.Fatalf("resident boxes=%d all local packs=%d", boxes, bytes.Count(shop, []byte(localPackPrefix)))
	}
	assertSavedProgress(t, s)
}

func TestResourceShopRejectsMissingClientSettings(t *testing.T) {
	s := shopFixture(t)
	for _, id := range []string{"GiftBox_BattleSuit_GachaLC19_Lite", "GiftBox_BattleSuit_25Xmas_Lite", "GiftBox_BattleSuit_SignIn_2026_Lite"} {
		box, ok := s.giftboxes[id]
		if !ok || box.clientDefined || strings.Contains(resourceBoxesCSV, id+",") {
			t.Fatal("unsafe client preview", id)
		}
	}
	original := bytes.Clone(s.partialShopsBody)
	const id = "GiftBox_BattleSuit_SSR_LCNewbie"
	box := s.giftboxes[id]
	box.clientDefined = false
	s.giftboxes[id] = box
	if err := s.configureOfflinePacks(packExample); err == nil || !strings.Contains(err.Error(), id) || !bytes.Equal(original, s.partialShopsBody) {
		t.Fatalf("invalid overlay published: %v", err)
	}
}

func TestTutorialKeepsLocalNicknameAndReplayExperience(t *testing.T) {
	s := shopFixture(t)
	for _, name := range []string{"stage_avg01a", "stage_avg01b", "stage_easy0101", "stage_easy0102", "gacha_play", "gacha_play2", "player_counts", "mission_reward"} {
		replay := replayForProgress(t, name)
		original := bytes.Clone(replay)
		before := gachaBytes(mustDeltaModule(t, replay, 2), 2)
		for _, nickname := range []string{"新档小橘", "second"} {
			s.offlineAccount = &offlineAccountState{Nickname: nickname}
			var got []byte
			switch name {
			case "player_counts":
				s.playerCountsBody = replay
				got = dailyCall(t, s, "POST", "/player/counts", nil, 200)
			case "mission_reward":
				s.missionRewardBody = replay
				got = dailyCall(t, s, "POST", "/player/character/test/other", nil, 200)
			default:
				got = s.projectTutorialDelta(replay)
			}
			want, ok := pbwire.ReplaceBytes(before, 4, []byte(nickname))
			if !ok || !bytes.Equal(gachaBytes(mustDeltaModule(t, got, 2), 2), want) || !bytes.Equal(replay, original) {
				t.Fatal("wrong profile or mutated replay:", name, nickname)
			}
		}
	}
}

func TestTemplateUID(t *testing.T) {
	const id = "LOCALPLAYERAAAAAAAAAAAAAAA"
	profile := pbwire.AppendBytes(nil, 1, []byte(id))
	profile = pbwire.AppendBytes(profile, 2, []byte(id))
	for _, tc := range []struct{ third, want string }{{id, id}, {"other", "OFFLINEPLAYERAAAAAAAAAAAAA"}} {
		p := pbwire.AppendBytes(profile, 3, []byte(tc.third))
		login := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 2, p)))
		if got := templateUID(login); got != tc.want {
			t.Fatalf("got %q want %q", got, tc.want)
		}
	}
}
