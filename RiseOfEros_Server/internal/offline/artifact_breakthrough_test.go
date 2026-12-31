package offline

import (
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func artifactSetCustom(t *testing.T, s *Server, artifactUID string, updates map[string]string) {
	t.Helper()
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	idx, _, module, err := loginModule(blocks, 7)
	if err != nil || idx < 0 {
		t.Fatalf("artifact module missing: %v", err)
	}
	_, state, ok := lookupSuitEntry(module, artifactUID)
	if !ok {
		t.Fatalf("artifact %q not in module 7", artifactUID)
	}
	kv := itemCustomDataMap(state)
	for k, v := range updates {
		kv[k] = v
	}
	updated, _, serr := setSuitCustomData(state, kv)
	if serr != nil {
		t.Fatal(serr)
	}
	var out []byte
	for _, e := range gachaEntriesOf(module) {
		id := protoStringField(e.Data, 1)
		if id == artifactUID {
			out = pbwire.AppendBytes(out, 1, gachaEntry(id, updated))
			continue
		}
		out = appendField(out, e)
	}
	if blocks, err = setLoginModule(blocks, idx, 7, out); err != nil {
		t.Fatal(err)
	}
	s.loginBody = rebuildBlk2(top, blocks)
}

func artifactDuplicates(t *testing.T, s *Server, itemID string) []string {
	t.Helper()
	var uids []string
	for uid, state := range artifactEntries(s.loginBody) {
		if protoStringField(state, 2) == itemID {
			uids = append(uids, uid)
		}
	}
	return uids
}

func breakthroughPayment(id, kind string, count uint64, uid string) []byte {
	p := pbwire.AppendBytes(nil, 1, []byte(id))
	p = pbwire.AppendBytes(p, 2, []byte(kind))
	p = pbwire.AppendUvarint(p, 3, count)
	if uid != "" {
		p = pbwire.AppendBytes(p, 4, []byte(uid))
	}
	return p
}

// seedBreakthroughFixture: two copies of artifact_Uni_SSR_1 + one
// artifact_transcend_2; first copy is raised to level 25 (SSR stage-0 cap).
func seedBreakthroughFixture(t *testing.T) *Server {
	t.Helper()
	s := gachaFixture(t)
	seedTestArtifacts(t, s, []string{"artifact_Uni_SSR_1", "artifact_Uni_SSR_1"})
	tx, err := newItemGrant(s, s.loginBody, 1798640000)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.grant(shopItem{ID: "artifact_transcend_2", Kind: "ArtifactBreakThroughItem", Count: 1}); err != nil {
		t.Fatalf("grant artifact_transcend_2: %v", err)
	}
	if _, status, err := tx.commit(1798640001); err != nil || status != 200 {
		t.Fatalf("seed commit = %d, %v", status, err)
	}
	return s
}

func pickBreakthroughPair(t *testing.T, s *Server) (target, duplicate string) {
	t.Helper()
	uids := artifactDuplicates(t, s, "artifact_Uni_SSR_1")
	if len(uids) != 2 {
		t.Fatalf("duplicate artifacts = %d, want 2", len(uids))
	}
	return uids[0], uids[1]
}

func TestArtifactBreakthroughConsumesDuplicateGoldAndTranscend(t *testing.T) {
	s := seedBreakthroughFixture(t)
	target, duplicate := pickBreakthroughPair(t, s)
	artifactSetCustom(t, s, target, map[string]string{"Level": "25", "Exp": "0", "BreakThroughLevel": "0"})
	goldBefore := itemCountOf(t, s.loginBody, "gold")

	req := pbwire.AppendBytes(nil, 3, breakthroughPayment("artifact_Uni_SSR_1", "Artifact", 1, duplicate))
	req = pbwire.AppendBytes(req, 3, breakthroughPayment("artifact_transcend_2", "ArtifactBreakThroughItem", 1, "artifact_transcend_2"))
	req = pbwire.AppendBytes(req, 3, breakthroughPayment("gold", "Gold", 1000, ""))

	tx, err := newItemGrant(s, s.loginBody, 1798650000)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.breakthroughArtifactLocked(tx, target, req); err != nil || status != 200 {
		t.Fatalf("breakthroughArtifactLocked = %d, %v", status, err)
	}
	if _, status, err := tx.commit(1798650001); err != nil || status != 200 {
		t.Fatalf("commit = %d, %v", status, err)
	}
	after := artifactEntries(s.loginBody)
	if _, exists := after[duplicate]; exists {
		t.Fatalf("duplicate %s still exists", duplicate)
	}
	state := after[target]
	if state == nil {
		t.Fatal("target missing after breakthrough")
	}
	stage, _ := suitProgressValue(state, "BreakThroughLevel", 0)
	lv, _ := suitProgressValue(state, "Level", 1)
	if stage != 1 || lv != 25 {
		t.Fatalf("target = stage %d level %d, want stage 1 level 25", stage, lv)
	}
	if got := itemCountOf(t, s.loginBody, "artifact_transcend_2"); got != 0 {
		t.Fatalf("artifact_transcend_2 remaining = %d, want 0", got)
	}
	if spent := goldBefore - itemCountOf(t, s.loginBody, "gold"); spent != 1000 {
		t.Fatalf("gold spent = %d, want 1000", spent)
	}
}

func TestArtifactBreakthroughRejectsInvalidRequests(t *testing.T) {
	cases := []struct {
		name     string
		level    string
		src      uint64
		payments func(target, duplicate string) [][]byte
		want     int
	}{
		{
			name:  "stale source stage",
			level: "25",
			src:   1,
			payments: func(_, duplicate string) [][]byte {
				return [][]byte{breakthroughPayment("artifact_Uni_SSR_1", "Artifact", 1, duplicate)}
			},
			want: 409,
		},
		{
			name:  "wrong duplicate item id",
			level: "25",
			payments: func(_, duplicate string) [][]byte {
				return [][]byte{breakthroughPayment("artifact_Uni_SSR_2", "Artifact", 1, duplicate)}
			},
			want: 409,
		},
		{
			name:  "self as duplicate",
			level: "25",
			payments: func(target, _ string) [][]byte {
				return [][]byte{breakthroughPayment("artifact_Uni_SSR_1", "Artifact", 1, target)}
			},
			want: 400,
		},
		{
			name:  "no duplicate",
			level: "25",
			payments: func(_, _ string) [][]byte {
				return [][]byte{breakthroughPayment("artifact_transcend_2", "ArtifactBreakThroughItem", 1, "artifact_transcend_2")}
			},
			want: 400,
		},
		{
			name:  "maxed stage",
			level: "40",
			payments: func(_, duplicate string) [][]byte {
				return [][]byte{breakthroughPayment("artifact_Uni_SSR_1", "Artifact", 1, duplicate)}
			},
			want: 409,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := seedBreakthroughFixture(t)
			target, duplicate := pickBreakthroughPair(t, s)
			updates := map[string]string{"Level": tc.level, "Exp": "0", "BreakThroughLevel": "0"}
			if tc.name == "maxed stage" {
				updates["BreakThroughLevel"] = "5"
			}
			artifactSetCustom(t, s, target, updates)
			req := pbwire.AppendUvarint(nil, 1, tc.src)
			for _, p := range tc.payments(target, duplicate) {
				req = pbwire.AppendBytes(req, 3, p)
			}
			tx, err := newItemGrant(s, s.loginBody, 1798650000)
			if err != nil {
				t.Fatal(err)
			}
			status, err := s.breakthroughArtifactLocked(tx, target, req)
			if status != tc.want || err == nil {
				t.Fatalf("status = %d, %v; want %d", status, err, tc.want)
			}
			// Failure must not mutate the transactional state.
			entries := artifactEntries(s.loginBody)
			if _, ok := entries[duplicate]; !ok {
				t.Fatal("duplicate removed on rejected breakthrough")
			}
		})
	}
}

func TestArtifactBreakthroughBatchConsumesTwoDuplicates(t *testing.T) {
	s := gachaFixture(t)
	seedTestArtifacts(t, s, []string{"artifact_Uni_SSR_1", "artifact_Uni_SSR_1", "artifact_Uni_SSR_1"})
	uids := artifactDuplicates(t, s, "artifact_Uni_SSR_1")
	if len(uids) != 3 {
		t.Fatalf("duplicate artifacts = %d, want 3", len(uids))
	}
	target := uids[0]
	artifactSetCustom(t, s, target, map[string]string{"Level": "25", "Exp": "0", "BreakThroughLevel": "0"})
	seedTx, err := newItemGrant(s, s.loginBody, 1798640000)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedTx.grant(shopItem{ID: "gold", Kind: "Gold", Count: 50000}); err != nil {
		t.Fatalf("grant gold: %v", err)
	}
	if _, status, err := seedTx.commit(1798640001); err != nil || status != 200 {
		t.Fatalf("seed gold commit = %d, %v", status, err)
	}
	goldBefore := itemCountOf(t, s.loginBody, "gold")
	// 实测客户端请求：两个 #3 payment，无 #1 Src，无金币/材料条目。
	req := pbwire.AppendBytes(nil, 3, breakthroughPayment("artifact_Uni_SSR_1", "Artifact", 1, uids[1]))
	req = pbwire.AppendBytes(req, 3, breakthroughPayment("artifact_Uni_SSR_1", "Artifact", 1, uids[2]))
	tx, err := newItemGrant(s, s.loginBody, 1798650000)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.breakthroughArtifactLocked(tx, target, req); err != nil || status != 200 {
		t.Fatalf("breakthroughArtifactLocked = %d, %v", status, err)
	}
	if _, status, err := tx.commit(1798650001); err != nil || status != 200 {
		t.Fatalf("commit = %d, %v", status, err)
	}
	after := artifactEntries(s.loginBody)
	if _, exists := after[uids[1]]; exists {
		t.Fatalf("duplicate %s still exists", uids[1])
	}
	if _, exists := after[uids[2]]; exists {
		t.Fatalf("duplicate %s still exists", uids[2])
	}
	state := after[target]
	if state == nil {
		t.Fatal("target missing after breakthrough")
	}
	stage, _ := suitProgressValue(state, "BreakThroughLevel", 0)
	lv, _ := suitProgressValue(state, "Level", 1)
	if stage != 2 || lv != 25 {
		t.Fatalf("target = stage %d level %d, want stage 2 level 25", stage, lv)
	}
	if spent := goldBefore - itemCountOf(t, s.loginBody, "gold"); spent != 6000 {
		t.Fatalf("gold spent = %d, want 6000", spent)
	}
}

func TestArtifactBreakthroughIgnoresCurrentLevel(t *testing.T) {
	s := seedBreakthroughFixture(t)
	target, duplicate := pickBreakthroughPair(t, s)
	// 实测反馈：突破与升级互相独立，突破阶段只决定升级等级上限，
	// 1 级神器带同名复制品也应能直接突破。
	artifactSetCustom(t, s, target, map[string]string{"Level": "1", "Exp": "0", "BreakThroughLevel": "0"})
	req := pbwire.AppendBytes(nil, 3, breakthroughPayment("artifact_Uni_SSR_1", "Artifact", 1, duplicate))
	tx, err := newItemGrant(s, s.loginBody, 1798650000)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := s.breakthroughArtifactLocked(tx, target, req); err != nil || status != 200 {
		t.Fatalf("breakthroughArtifactLocked = %d, %v", status, err)
	}
	if _, status, err := tx.commit(1798650001); err != nil || status != 200 {
		t.Fatalf("commit = %d, %v", status, err)
	}
	after := artifactEntries(s.loginBody)
	if _, exists := after[duplicate]; exists {
		t.Fatalf("duplicate %s still exists", duplicate)
	}
	state := after[target]
	if state == nil {
		t.Fatal("target missing after breakthrough")
	}
	stage, _ := suitProgressValue(state, "BreakThroughLevel", 0)
	lv, _ := suitProgressValue(state, "Level", 1)
	if stage != 1 || lv != 1 {
		t.Fatalf("target = stage %d level %d, want stage 1 level 1", stage, lv)
	}
	rules, rerr := artifactProgression()
	if rerr != nil {
		t.Fatal(rerr)
	}
	if cap := rules.caps[2][stage]; cap.level != 28 {
		t.Fatalf("ssr stage %d cap level = %d, want 28", stage, cap.level)
	}
}
