package offline

import (
	"testing"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// stripMailEntries removes all existing mails so a fixture can exercise the
// empty-mailbox (fresh account) path.
func stripMailEntries(t *testing.T, login []byte) []byte {
	t.Helper()
	top, blocks, err := splitBlk2(login)
	if err != nil {
		t.Fatal(err)
	}
	idx := findMailBlock(blocks)
	if idx < 0 {
		t.Fatal("mail block not found")
	}
	fs, err := blockFields(blocks, idx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range fs {
		if fs[i].Num == 10 && fs[i].Wire == 2 {
			// Keep the mailbox metadata marker (#2 = 1) but remove every mail entry,
			// matching a fresh account's empty mailbox layout.
			fs[i].Data = encodeFields([]pbwire.Field{{Num: 2, Wire: 0, Var: 1}})
		}
	}
	if err := setBlockFields(blocks, idx, fs); err != nil {
		t.Fatal(err)
	}
	return rebuildBlk2(top, blocks)
}

func TestDailyOfflineMailCreatesFromEmptyMailbox(t *testing.T) {
	s := gachaFixture(t)
	login := stripMailEntries(t, s.loginBody)
	if mails, err := Mails(login); err != nil || len(mails) != 0 {
		t.Fatalf("expected empty mailbox, got %d mails err=%v", len(mails), err)
	}
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.Local)
	updated, changed, err := ensureDailyOfflineMail(login, now)
	if err != nil || !changed {
		t.Fatalf("ensureDailyOfflineMail changed=%v err=%v", changed, err)
	}
	mails, err := Mails(updated)
	if err != nil || len(mails) != 1 {
		t.Fatalf("mails=%d err=%v", len(mails), err)
	}
	got := map[string]uint64{}
	for _, it := range mails[0].Items {
		got[it.ID] = it.Count
	}
	if got["diamond"] != 10000 || got["gem"] != 10000 || got["pass_accessory_token"] != 100 {
		t.Fatalf("unexpected daily mail items: %#v", got)
	}
	if m := mailEntryRaw(t, updated, mails[0].ID); mailClaimed(m) {
		t.Fatal("new daily mail must start unclaimed")
	}
	// 同一天重复调用必须幂等。
	again, changed2, err := ensureDailyOfflineMail(updated, now)
	if err != nil || changed2 {
		t.Fatalf("second ensure changed=%v err=%v", changed2, err)
	}
	if len(again) != len(updated) {
		t.Fatalf("idempotent login length changed: %d -> %d", len(updated), len(again))
	}
	if mails2, _ := Mails(again); len(mails2) != 1 {
		t.Fatalf("duplicate daily mail inserted: %d", len(mails2))
	}
}

func TestDailyOfflineMailUniqueKeyUsesField15(t *testing.T) {
	s := gachaFixture(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.Local)
	updated, _, err := ensureDailyOfflineMail(s.loginBody, now)
	if err != nil {
		t.Fatal(err)
	}
	date := now.Format("2006-01-02")
	key := dailyOfflineMailPrefix + ":" + date + ":" + templateUID(updated)
	ok, err := hasMailUniqueKey(updated, key)
	if err != nil || !ok {
		t.Fatalf("hasMailUniqueKey=%v err=%v", ok, err)
	}
	// Verify the key is encoded as a string field #15 in the inserted entry.
	mails, _ := Mails(updated)
	if len(mails) == 0 {
		t.Fatal("no mails after ensure")
	}
	found := false
	for _, m := range mails {
		raw := mailEntryRaw(t, updated, m.ID)
		fs, err := pbwire.Decode(raw)
		if err != nil {
			continue
		}
		for _, f := range fs {
			if f.Num == 15 && f.Wire == 2 && string(f.Data) == key {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("field 15 unique key not found on daily mail entry")
	}
}
