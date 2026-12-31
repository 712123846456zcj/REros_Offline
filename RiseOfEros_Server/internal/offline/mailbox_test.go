package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// mailboxRedeemReq 构造 POST /player/mailbox/redeem 请求：repeated #1 mailId。
func mailboxRedeemReq(ids ...string) []byte {
	var b []byte
	for _, id := range ids {
		b = pbwire.AppendBytes(b, 1, []byte(id))
	}
	return b
}

// mailEntryRaw 取模块 10 里指定邮件 id 的原始字节。
func mailEntryRaw(t *testing.T, login []byte, id string) []byte {
	t.Helper()
	_, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx := findMailBlock(blocks)
	if idx < 0 {
		t.Fatal("mail block not found")
	}
	_, entries, err := mailEntriesField(blocks, idx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Num == 1 && e.Wire == 2 && protoStringField(e.Data, 1) == id {
			return e.Data
		}
	}
	t.Fatalf("mail %q not found", id)
	return nil
}

func TestMailboxRedeemClaimsAttachments(t *testing.T) {
	s := gachaFixture(t)
	if _, err := Mails(s.loginBody); err != nil {
		t.Skipf("replay login.proto 无邮箱模块，跳过: %v", err)
	}
	before := itemCountOf(t, s.loginBody, "gem")
	var m Mail
	var err error
	s.loginBody, m, err = AddMail(s.loginBody, "测试邮件", "正文", []MailItem{{ID: "gem", Type: "Gem", Count: 100}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if mailClaimed(mailEntryRaw(t, s.loginBody, m.ID)) {
		t.Fatal("new mail already claimed")
	}

	delta, status, err := s.commitMailboxRedeemLocked([]string{m.ID}, 1700000000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("redeem status=%d err=%v", status, err)
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != before+100 {
		t.Fatalf("gem = %d, want %d", got, before+100)
	}
	if !mailClaimed(mailEntryRaw(t, s.loginBody, m.ID)) {
		t.Fatal("mail not marked itemGiven after redeem")
	}
	if recs := gainItemRecords(t, delta); len(recs) != 1 {
		t.Fatalf("gain records = %d, want 1", len(recs))
	}
	mods := deltaMods(t, delta)
	if _, ok := mods[10]; !ok {
		t.Fatal("delta missing mail module 10")
	}
	if _, ok := mods[3]; !ok {
		t.Fatal("delta missing inventory module 3")
	}

	// 重复领取：幂等 200，不再发奖。
	delta2, status, err := s.commitMailboxRedeemLocked([]string{m.ID}, 1700000000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("second redeem status=%d err=%v", status, err)
	}
	if recs := gainItemRecords(t, delta2); len(recs) != 0 {
		t.Fatalf("second redeem emitted %d gain records, want 0", len(recs))
	}
	if got := itemCountOf(t, s.loginBody, "gem"); got != before+100 {
		t.Fatalf("gem after second redeem = %d, want %d", got, before+100)
	}
}

func TestNormalizeMailAttachmentKinds(t *testing.T) {
	s := gachaFixture(t)
	var m Mail
	var err error
	// 历史 GM 把 items.csv 的 type 列（Offense）当附件类型，客户端图标显示 ???。
	s.loginBody, m, err = AddMail(s.loginBody, "旧邮件", "正文",
		[]MailItem{{ID: "suit_Kart_14", Type: "Offense", Count: 1}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(mailEntryRaw(t, s.loginBody, m.ID), []byte("BattleSuit")) {
		t.Fatal("fixture mail unexpectedly already normalized")
	}
	normalized, changed, err := normalizeMailAttachmentKinds(s.loginBody)
	if err != nil || !changed {
		t.Fatalf("normalize changed=%v err=%v", changed, err)
	}
	raw := mailEntryRaw(t, normalized, m.ID)
	if !bytes.Contains(raw, []byte("BattleSuit")) || bytes.Contains(raw, []byte("Offense")) {
		t.Fatalf("mail attachment kind not normalized: %x", raw)
	}
	if _, changed, err := normalizeMailAttachmentKinds(normalized); err != nil || changed {
		t.Fatalf("second normalize changed=%v err=%v", changed, err)
	}
}

func TestMailboxRedeemIncludesInstanceRecords(t *testing.T) {
	s := gachaFixture(t)
	if len(s.equipment) == 0 {
		t.Skip("equipment table not loaded")
	}
	var m Mail
	var err error
	s.loginBody, m, err = AddMail(s.loginBody, "装备邮件", "正文",
		[]MailItem{{ID: "eqpt_T1_Def_shoes_Green", Type: "Equipment", Count: 1}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, equipBefore, _ := loginModule(blocks, 8)
	beforeN := len(gachaEntriesOf(equipBefore))

	delta, status, err := s.commitMailboxRedeemLocked([]string{m.ID}, 1700000000)
	if err != nil || status != http.StatusOK {
		t.Fatalf("redeem status=%d err=%v", status, err)
	}
	recs := gainItemRecords(t, delta)
	if len(recs) != 1 {
		t.Fatalf("instance-kind attachment emitted %d gain records, want 1", len(recs))
	}
	if rec := recs[0]; !bytes.Contains(rec, []byte("eqpt_T1_Def_shoes_Green")) || !bytes.Contains(rec, []byte("Equipment")) {
		t.Fatalf("equipment reward record missing item identity: %x", rec)
	}
	// 抽卡形态记录：#2 popup 状态需带 #6=1（新获得标记），客户端用它渲染实例奖励卡。
	var popup []byte
	for _, f := range mustFields(recs[0]) {
		if f.Num == 2 && f.Wire == 2 {
			popup = f.Data
		}
	}
	if popup == nil {
		t.Fatal("equipment reward record missing popup field")
	}
	var state []byte
	for _, f := range mustFields(popup) {
		if f.Num == 2 && f.Wire == 2 {
			state = f.Data
		}
	}
	if len(state) == 0 {
		t.Fatal("equipment reward record missing popup state")
	}
	isNew := false
	for _, f := range mustFields(state) {
		if f.Num == 6 && f.Wire == 0 && f.Var == 1 {
			isNew = true
		}
	}
	if !isNew {
		t.Fatal("equipment popup state missing #6=1 new flag")
	}
	_, blocks, err = splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, equipAfter, _ := loginModule(blocks, 8)
	if len(gachaEntriesOf(equipAfter)) != beforeN+1 {
		t.Fatalf("module 8 entries = %d, want %d", len(gachaEntriesOf(equipAfter)), beforeN+1)
	}
	if _, ok := deltaMods(t, delta)[8]; !ok {
		t.Fatal("delta missing equipment module 8")
	}
	if itemCountOf(t, s.loginBody, "eqpt_T1_Def_shoes_Green") != 0 {
		t.Fatal("equipment leaked into inventory module 3")
	}
}

func TestMailboxRedeemRoute(t *testing.T) {
	s := gachaFixture(t)
	var m Mail
	var err error
	s.loginBody, m, err = AddMail(s.loginBody, "路由测试", "正文", []MailItem{{ID: "gem", Type: "Gem", Count: 5}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/player/mailbox/redeem", strings.NewReader(string(mailboxRedeemReq(m.ID))))
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("POST /player/mailbox/redeem: code=%d len=%d", w.Code, w.Body.Len())
	}
}

func TestStackableRewardsFilter(t *testing.T) {
	items := []stageRewardItem{
		{ID: "gem", Kind: "Gem", Count: 30},
		{ID: "eqpt_T1_Def_shoes_Green", Kind: "Equipment", Count: 1},
		{ID: "suit_Misa_3", Kind: "BattleSuit", Count: 1},
		{ID: "gold", Kind: "Gold", Count: 2000},
	}
	got := stackableRewards(items)
	if len(got) != 2 || got[0].ID != "gem" || got[1].ID != "gold" {
		t.Fatalf("stackableRewards = %+v", got)
	}
}

func TestMailboxDeleteRead(t *testing.T) {
	s := gachaFixture(t)
	var a, b Mail
	var err error
	s.loginBody, a, err = AddMail(s.loginBody, "已读邮件", "正文", []MailItem{{ID: "gem", Type: "Gem", Count: 10}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	s.loginBody, b, err = AddMail(s.loginBody, "未读邮件", "正文", []MailItem{{ID: "gem", Type: "Gem", Count: 20}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, status, err := s.commitMailboxRedeemLocked([]string{a.ID}, 1700000000); err != nil || status != http.StatusOK {
		t.Fatalf("redeem status=%d err=%v", status, err)
	}
	delta, status, err := s.commitMailboxDeleteLocked()
	if err != nil || status != http.StatusOK {
		t.Fatalf("delete status=%d err=%v", status, err)
	}
	if _, ok := deltaMods(t, delta)[10]; !ok {
		t.Fatal("delta missing mail module 10")
	}
	mails, err := Mails(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mails {
		if m.ID == a.ID {
			t.Fatal("read mail not deleted")
		}
	}
	foundB := false
	for _, m := range mails {
		if m.ID == b.ID {
			foundB = true
		}
	}
	if !foundB {
		t.Fatal("unread mail was deleted")
	}
	// 再删一次：无可删邮件，幂等 200。
	if _, status, err := s.commitMailboxDeleteLocked(); err != nil || status != http.StatusOK {
		t.Fatalf("second delete status=%d err=%v", status, err)
	}
}

func TestEnsureMailModuleRestoresMissingState(t *testing.T) {
	s := gachaFixture(t)
	top, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	filtered := make([]pbwire.Field, 0, len(blocks))
	for _, block := range blocks {
		if block.Num != 2 || block.Wire != 2 {
			filtered = append(filtered, block)
			continue
		}
		fields, err := pbwire.Decode(block.Data)
		if err != nil {
			t.Fatal(err)
		}
		hasMailModule := false
		for _, field := range fields {
			if field.Num == 10 && field.Wire == 2 {
				hasMailModule = true
				break
			}
		}
		if !hasMailModule {
			filtered = append(filtered, block)
		}
	}
	loginWithoutMail := rebuildBlk2(top, filtered)
	if _, err := Mails(loginWithoutMail); err == nil {
		t.Fatal("mail read unexpectedly succeeded before module migration")
	}
	repaired, changed, err := ensureMailModule(loginWithoutMail, s.loginBody)
	if err != nil || !changed {
		t.Fatalf("ensureMailModule changed=%v err=%v", changed, err)
	}
	if _, err := Mails(repaired); err != nil {
		t.Fatalf("mail read after migration: %v", err)
	}
	withMail, mail, err := AddMail(repaired, "GM migration test", "body", []MailItem{{ID: "gem", Type: "Gem", Count: 1}}, 7)
	if err != nil {
		t.Fatalf("mail send after migration: %v", err)
	}
	mails, err := Mails(withMail)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range mails {
		if item.ID == mail.ID && item.Title == mail.Title {
			found = true
		}
	}
	if !found {
		t.Fatal("new mail missing after migration")
	}
	if again, changed, err := ensureMailModule(repaired, s.loginBody); err != nil || changed || !bytes.Equal(again, repaired) {
		t.Fatalf("second migration changed=%v err=%v", changed, err)
	}
}

func TestProjectMailboxPartialUsesCurrentLogin(t *testing.T) {
	s := gachaFixture(t)
	updated, mail, err := AddMail(s.loginBody, "live projection", "immediate", nil, 7)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(s.partialBody, []byte(mail.ID)) {
		t.Fatal("static partial unexpectedly contains newly added mail")
	}
	projected, err := projectMailboxPartial(s.partialBody, updated)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(projected, []byte(mail.ID)) {
		t.Fatal("mailbox partial omitted current mail")
	}

	s.loginBody = updated
	req := httptest.NewRequest(http.MethodGet, "/player/partial?proj=mailbox", nil)
	res := httptest.NewRecorder()
	s.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("mailbox partial status=%d body=%s", res.Code, res.Body.String())
	}
	if !bytes.Contains(res.Body.Bytes(), []byte(mail.ID)) {
		t.Fatal("mailbox route did not return current mail")
	}
}

func TestAddMailDoesNotInheritClaimedState(t *testing.T) {
	s := gachaFixture(t)
	first, _, err := AddMail(s.loginBody, "first", "body", []MailItem{{ID: "gem", Type: "Gem", Count: 1}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	top, firstBlocks, err := splitBlk2(first)
	if err != nil {
		t.Fatal(err)
	}
	firstIdx := findMailBlock(firstBlocks)
	fieldIdx, entries, err := mailEntriesField(firstBlocks, firstIdx)
	if err != nil || len(entries) == 0 {
		t.Fatalf("first mail missing: %v", err)
	}
	entries[0].Data = markMailClaimed(entries[0].Data)
	fs, err := blockFields(firstBlocks, firstIdx)
	if err != nil {
		t.Fatal(err)
	}
	fs[fieldIdx].Data = encodeFields(entries)
	if err := setBlockFields(firstBlocks, firstIdx, fs); err != nil {
		t.Fatal(err)
	}
	claimedLogin := rebuildBlk2(top, firstBlocks)

	second, secondMail, err := AddMail(claimedLogin, "second", "body", []MailItem{{ID: "break_through_offense_0", Type: "BattleSuitBreakThrough", Count: 1}}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if mailClaimed(mailEntryRaw(t, second, secondMail.ID)) || mailRead(mailEntryRaw(t, second, secondMail.ID)) {
		t.Fatal("new mail inherited claimed/read state")
	}
	parsed, err := Mails(second)
	if err != nil {
		t.Fatal(err)
	}
	for _, mail := range parsed {
		if mail.ID == secondMail.ID {
			if len(mail.Items) != 1 || mail.Items[0].ID != "break_through_offense_0" || mail.Items[0].Type != "BattleSuitBreakThrough" {
				t.Fatalf("new mail attachment = %#v", mail.Items)
			}
			return
		}
	}
	t.Fatal("second mail missing")
}
