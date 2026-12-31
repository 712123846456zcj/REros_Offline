package offline

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func artifactEntries(login []byte) map[string][]byte {
	module := gachaBytes(loginModuleBlock(login, 7), 7)
	out := map[string][]byte{}
	for _, e := range gachaEntriesOf(module) {
		out[protoStringField(e.Data, 1)] = gachaBytes(e.Data, 2)
	}
	return out
}

func seedTestArtifacts(t *testing.T, s *Server, ids []string) {
	t.Helper()
	tx, err := newItemGrant(s, s.loginBody, 1798640000)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := tx.grant(shopItem{ID: id, Kind: "Artifact", Count: 1}); err != nil {
			t.Fatalf("grant %s: %v", id, err)
		}
	}
	if _, status, err := tx.commit(1798640001); err != nil || status != 200 {
		t.Fatalf("seed commit = %d, %v", status, err)
	}
}

func TestArtifactUpgradeConsumesMaterialsAndLevels(t *testing.T) {
	s := gachaFixture(t)
	seed := []string{"artifact_Uni_SSR_1"}
	for i := 1; i <= 13; i++ {
		seed = append(seed, "artifact_Uni_R_"+strconv.Itoa(i))
	}
	seedTestArtifacts(t, s, seed)
	entries := artifactEntries(s.loginBody)
	var target string
	var materials []string
	for uid, state := range entries {
		rarity, _ := suitProgressValue(state, "Rarity", 0)
		lv, _ := suitProgressValue(state, "Level", 1)
		exp, _ := suitProgressValue(state, "Exp", 0)
		if rarity == 2 && lv == 1 && exp == 0 && target == "" {
			target = uid
		} else if rarity == 0 && lv == 1 && exp == 0 && len(materials) < 13 {
			materials = append(materials, uid)
		}
	}
	if target == "" || len(materials) < 13 {
		t.Fatalf("fixture lacks artifacts: target=%q materials=%d", target, len(materials))
	}
	var req []byte
	req = pbwire.AppendUvarint(req, 2, 1)
	for _, uid := range materials {
		p := pbwire.AppendBytes(nil, 1, []byte(protoStringField(entries[uid], 2)))
		p = pbwire.AppendBytes(p, 2, []byte("Artifact"))
		p = pbwire.AppendUvarint(p, 3, 1)
		p = pbwire.AppendBytes(p, 4, []byte(uid))
		req = pbwire.AppendBytes(req, 3, p)
	}
	goldBefore := itemCountOf(t, s.loginBody, "gold")
	tx, err := newItemGrant(s, s.loginBody, 1798650000)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.upgradeArtifactLocked(tx, target, req); err != nil || status != 200 {
		t.Fatalf("upgradeArtifactLocked = %d, %v", status, err)
	}
	if _, status, err := tx.commit(1798650001); err != nil || status != 200 {
		t.Fatalf("commit = %d, %v", status, err)
	}
	after := artifactEntries(s.loginBody)
	for _, uid := range materials {
		if _, exists := after[uid]; exists {
			t.Fatalf("material %s still exists", uid)
		}
	}
	state := after[target]
	if state == nil {
		t.Fatal("target missing after upgrade")
	}
	lv, _ := suitProgressValue(state, "Level", 1)
	exp, _ := suitProgressValue(state, "Exp", 0)
	// 13 R materials * 150 = 1950 exp; SSR level 2 threshold is 1800.
	if lv != 2 || exp != 150 {
		t.Fatalf("target progress = lv %d exp %d, want lv 2 exp 150", lv, exp)
	}
	goldAfter := itemCountOf(t, s.loginBody, "gold")
	if goldBefore-goldAfter != 1950*2 {
		t.Fatalf("gold spent = %d, want %d", goldBefore-goldAfter, 1950*2)
	}
}

func TestArtifactUpgradeConsumesArtifactExpItems(t *testing.T) {
	s := gachaFixture(t)
	seedTestArtifacts(t, s, []string{"artifact_Uni_SSR_1"})
	tx, err := newItemGrant(s, s.loginBody, 1798640000)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.grant(shopItem{ID: "exp_artifact_2", Kind: "ArtifactExp", Count: 2}); err != nil {
		t.Fatalf("grant exp_artifact_2: %v", err)
	}
	if _, status, err := tx.commit(1798640001); err != nil || status != 200 {
		t.Fatalf("seed commit = %d, %v", status, err)
	}
	entries := artifactEntries(s.loginBody)
	var target string
	for uid, state := range entries {
		rarity, _ := suitProgressValue(state, "Rarity", 0)
		lv, _ := suitProgressValue(state, "Level", 1)
		if rarity == 2 && lv == 1 && target == "" {
			target = uid
		}
	}
	if target == "" {
		t.Fatal("fixture lacks SSR artifact")
	}
	pay := pbwire.AppendBytes(nil, 1, []byte("exp_artifact_2"))
	pay = pbwire.AppendBytes(pay, 2, []byte("ArtifactExp"))
	pay = pbwire.AppendUvarint(pay, 3, 2)
	pay = pbwire.AppendBytes(pay, 4, []byte("exp_artifact_2"))
	req := pbwire.AppendUvarint(nil, 2, 1)
	req = pbwire.AppendBytes(req, 3, pay)
	goldBefore := itemCountOf(t, s.loginBody, "gold")
	tx, err = newItemGrant(s, s.loginBody, 1798650000)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.upgradeArtifactLocked(tx, target, req); err != nil || status != 200 {
		t.Fatalf("upgradeArtifactLocked = %d, %v", status, err)
	}
	if _, status, err := tx.commit(1798650001); err != nil || status != 200 {
		t.Fatalf("commit = %d, %v", status, err)
	}
	state := artifactEntries(s.loginBody)[target]
	if state == nil {
		t.Fatal("target missing after upgrade")
	}
	lv, _ := suitProgressValue(state, "Level", 1)
	exp, _ := suitProgressValue(state, "Exp", 0)
	// 2 * 300 = 600 exp; SSR level 2 threshold is 1800.
	if lv != 1 || exp != 600 {
		t.Fatalf("target progress = lv %d exp %d, want lv 1 exp 600", lv, exp)
	}
	if got := itemCountOf(t, s.loginBody, "exp_artifact_2"); got != 0 {
		t.Fatalf("exp_artifact_2 remaining = %d, want 0", got)
	}
	goldAfter := itemCountOf(t, s.loginBody, "gold")
	if goldBefore-goldAfter != 600*2 {
		t.Fatalf("gold spent = %d, want %d", goldBefore-goldAfter, 600*2)
	}
}

func TestArtifactUpgradeRejectsStaleLevelAndMaterial(t *testing.T) {
	s := gachaFixture(t)
	seedTestArtifacts(t, s, []string{"artifact_Uni_SSR_1", "artifact_Uni_R_1"})
	entries := artifactEntries(s.loginBody)
	var target, material string
	for uid, state := range entries {
		rarity, _ := suitProgressValue(state, "Rarity", 0)
		lv, _ := suitProgressValue(state, "Level", 1)
		exp, _ := suitProgressValue(state, "Exp", 0)
		if rarity == 2 && lv == 1 && exp == 0 && target == "" {
			target = uid
		} else if rarity == 0 && lv == 1 && exp == 0 && material == "" {
			material = uid
		}
	}
	if target == "" || material == "" {
		t.Fatal("fixture lacks artifacts")
	}
	pay := pbwire.AppendBytes(nil, 1, []byte(protoStringField(entries[material], 2)))
	pay = pbwire.AppendBytes(pay, 2, []byte("Artifact"))
	pay = pbwire.AppendUvarint(pay, 3, 1)
	pay = pbwire.AppendBytes(pay, 4, []byte(material))
	req := pbwire.AppendUvarint(nil, 2, 2) // stale level (target is level 1)
	req = pbwire.AppendBytes(req, 3, pay)
	tx, err := newItemGrant(s, s.loginBody, 1798650000)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.upgradeArtifactLocked(tx, target, req); status != 409 || err == nil {
		t.Fatalf("stale level = %d, %v; want 409", status, err)
	}
}

func TestArtifactUpgradeRespectsBreakthroughLevelCap(t *testing.T) {
	s := gachaFixture(t)
	seedTestArtifacts(t, s, []string{"artifact_Uni_SSR_1"})
	entries := artifactEntries(s.loginBody)
	var target string
	for uid, state := range entries {
		if protoStringField(state, 2) == "artifact_Uni_SSR_1" {
			target = uid
			break
		}
	}
	if target == "" {
		t.Fatal("fixture lacks SSR artifact")
	}
	// SSR 突破 0 阶段的升级上限为 25 级。
	artifactSetCustom(t, s, target, map[string]string{"Level": "25", "Exp": "0", "BreakThroughLevel": "0"})
	seedTx, err := newItemGrant(s, s.loginBody, 1798640010)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedTx.grant(shopItem{ID: "exp_artifact_2", Kind: "ArtifactExp", Count: 20}); err != nil {
		t.Fatalf("grant exp_artifact_2: %v", err)
	}
	if err := seedTx.grant(shopItem{ID: "gold", Kind: "Gold", Count: 20000}); err != nil {
		t.Fatalf("grant gold: %v", err)
	}
	if _, status, err := seedTx.commit(1798640011); err != nil || status != 200 {
		t.Fatalf("seed commit = %d, %v", status, err)
	}
	pay := pbwire.AppendBytes(nil, 1, []byte("exp_artifact_2"))
	pay = pbwire.AppendBytes(pay, 2, []byte("ArtifactExp"))
	pay = pbwire.AppendUvarint(pay, 3, 20)
	pay = pbwire.AppendBytes(pay, 4, []byte("exp_artifact_2"))
	req := pbwire.AppendUvarint(nil, 2, 25)
	req = pbwire.AppendBytes(req, 3, pay)

	tx, err := newItemGrant(s, s.loginBody, 1798650010)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.upgradeArtifactLocked(tx, target, req); err == nil || status != http.StatusConflict {
		t.Fatalf("stage0 upgrade = %d, %v; want 409 at level cap", status, err)
	}
	artifactSetCustom(t, s, target, map[string]string{"BreakThroughLevel": "1"})
	tx, err = newItemGrant(s, s.loginBody, 1798650011)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.upgradeArtifactLocked(tx, target, req); err != nil || status != 200 {
		t.Fatalf("stage1 upgrade = %d, %v; want 200", status, err)
	}
	if _, status, err := tx.commit(1798650012); err != nil || status != 200 {
		t.Fatalf("commit = %d, %v", status, err)
	}
	lv, _ := suitProgressValue(artifactEntries(s.loginBody)[target], "Level", 1)
	if lv <= 25 {
		t.Fatalf("level after stage1 upgrade = %d, want > 25", lv)
	}
}
