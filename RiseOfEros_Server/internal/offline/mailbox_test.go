package offline

import (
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

func TestMailboxRedeemSkipsInstanceRecords(t *testing.T) {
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
	if recs := gainItemRecords(t, delta); len(recs) != 0 {
		t.Fatalf("instance-kind attachment emitted %d gain records, want 0", len(recs))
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
