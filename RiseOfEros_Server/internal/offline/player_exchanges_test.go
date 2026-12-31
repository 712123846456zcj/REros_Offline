package offline

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func exchangeInstanceMsg(id, typ string, qty uint64, uid string) []byte {
	b := pbwire.AppendBytes(nil, 1, []byte(id))
	b = pbwire.AppendBytes(b, 2, []byte(typ))
	b = pbwire.AppendUvarint(b, 3, qty)
	return pbwire.AppendBytes(b, 4, []byte(uid))
}

func exchangesBody(reqs ...[]byte) []byte {
	var b []byte
	for _, req := range reqs {
		b = pbwire.AppendBytes(b, 1, req)
	}
	return b
}

func sellRequest(source, gold []byte) []byte {
	return exchangeReqBody("Sell", source, gold)
}

func artifactUIDByItemID(t *testing.T, login []byte, itemID string) string {
	t.Helper()
	for uid, state := range artifactEntries(login) {
		if protoStringField(state, 2) == itemID {
			return uid
		}
	}
	t.Fatalf("artifact %s not found in login", itemID)
	return ""
}

func postExchanges(t *testing.T, s *Server, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/player/exchanges", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.progressHandler(s.stagePlayerExchanges)(rec, req)
	return rec
}

func firstUvarintField(t *testing.T, body []byte, num int) uint64 {
	t.Helper()
	for _, f := range mustFields(body) {
		if f.Num == num {
			return f.Var
		}
	}
	return 0
}

func TestPlayerExchangesSellArtifact(t *testing.T) {
	s := gachaFixture(t)
	seedTestArtifacts(t, s, []string{"artifact_Uni_SSR_1"})
	uid := artifactUIDByItemID(t, s.loginBody, "artifact_Uni_SSR_1")
	beforeGold := invCount(t, s.loginBody, "gold")

	body := exchangesBody(sellRequest(
		exchangeInstanceMsg("artifact_Uni_SSR_1", "Artifact", 1, uid),
		exchangeItemMsg("gold", "Gold", 7500),
	))
	rec := postExchanges(t, s, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("sell status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() == 0 {
		t.Fatal("sell returned empty response")
	}
	if _, ok := artifactEntries(s.loginBody)[uid]; ok {
		t.Fatalf("artifact %s still present after sell", uid)
	}
	if got := invCount(t, s.loginBody, "gold"); got != beforeGold+7500 {
		t.Fatalf("gold = %d, want %d", got, beforeGold+7500)
	}
	if rev := firstUvarintField(t, rec.Body.Bytes(), 4); rev == 0 {
		t.Fatalf("response revision missing/zero: %x", rec.Body.Bytes())
	}
}

func TestPlayerExchangesSellBatchAndRejectInvalid(t *testing.T) {
	s := gachaFixture(t)
	seedTestArtifacts(t, s, []string{"artifact_Uni_SSR_1", "artifact_Uni_SR_1"})
	uid1 := artifactUIDByItemID(t, s.loginBody, "artifact_Uni_SSR_1")
	uid2 := artifactUIDByItemID(t, s.loginBody, "artifact_Uni_SR_1")
	beforeGold := invCount(t, s.loginBody, "gold")

	// 同一批重复出售同一实例 → 400，且不修改存档。
	dup := exchangesBody(
		sellRequest(exchangeInstanceMsg("artifact_Uni_SSR_1", "Artifact", 1, uid1), exchangeItemMsg("gold", "Gold", 100)),
		sellRequest(exchangeInstanceMsg("artifact_Uni_SSR_1", "Artifact", 1, uid1), exchangeItemMsg("gold", "Gold", 100)),
	)
	if rec := postExchanges(t, s, dup); rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate status = %d, want 400", rec.Code)
	}
	if got := invCount(t, s.loginBody, "gold"); got != beforeGold {
		t.Fatalf("gold changed after rejected duplicate: %d -> %d", beforeGold, got)
	}
	if _, ok := artifactEntries(s.loginBody)[uid1]; !ok {
		t.Fatal("artifact removed after rejected duplicate")
	}

	// 未知实例 → 404。
	missing := exchangesBody(sellRequest(
		exchangeInstanceMsg("artifact_Uni_SSR_1", "Artifact", 1, "no_such_uid"),
		exchangeItemMsg("gold", "Gold", 100),
	))
	if rec := postExchanges(t, s, missing); rec.Code != http.StatusNotFound {
		t.Fatalf("missing uid status = %d, want 404", rec.Code)
	}

	// 非金币 Exchange → 400。
	badCurrency := exchangesBody(sellRequest(
		exchangeInstanceMsg("artifact_Uni_SSR_1", "Artifact", 1, uid1),
		exchangeItemMsg("gem", "Gem", 100),
	))
	if rec := postExchanges(t, s, badCurrency); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad exchange status = %d, want 400", rec.Code)
	}

	// 批量出售两个实例：一次提交，金币按总额增加。
	batch := exchangesBody(
		sellRequest(exchangeInstanceMsg("artifact_Uni_SSR_1", "Artifact", 1, uid1), exchangeItemMsg("gold", "Gold", 7500)),
		sellRequest(exchangeInstanceMsg("artifact_Uni_SR_1", "Artifact", 1, uid2), exchangeItemMsg("gold", "Gold", 2500)),
	)
	rec := postExchanges(t, s, batch)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	entries := artifactEntries(s.loginBody)
	if _, ok := entries[uid1]; ok {
		t.Fatal("uid1 still present after batch sell")
	}
	if _, ok := entries[uid2]; ok {
		t.Fatal("uid2 still present after batch sell")
	}
	if got := invCount(t, s.loginBody, "gold"); got != beforeGold+10000 {
		t.Fatalf("gold = %d, want %d", got, beforeGold+10000)
	}
	if rec := postExchanges(t, s, batch); rec.Code == http.StatusOK {
		t.Fatal("re-selling removed artifacts unexpectedly succeeded")
	}
}

func TestPlayerExchangesMalformedRequest(t *testing.T) {
	s := gachaFixture(t)
	if rec := postExchanges(t, s, []byte{0xff, 0x01}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid protobuf status = %d, want 400", rec.Code)
	}
	if rec := postExchanges(t, s, []byte{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty body status = %d, want 400", rec.Code)
	}
}
