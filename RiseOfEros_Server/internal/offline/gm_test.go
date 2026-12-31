package offline

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGMItemLookupByName(t *testing.T) {
	rows := []ItemRow{
		{ID: "artifact_suit_Rana_2", Kind: "artifact", Type: "artifact", NameZH: "蒂雅的解放", NameEN: "Tia's Liberation"},
		{ID: "diamond", Kind: "item", Type: "Diamond", NameZH: "神之玉"},
	}
	if it, ok := lookupGMItem(rows, "artifact_suit_Rana_2"); !ok || it.ID != "artifact_suit_Rana_2" {
		t.Fatalf("id lookup failed: %+v %v", it, ok)
	}
	if it, ok := lookupGMItem(rows, "蒂雅的解放"); !ok || it.ID != "artifact_suit_Rana_2" {
		t.Fatalf("zh name lookup failed: %+v %v", it, ok)
	}
	if it, ok := lookupGMItem(rows, "tia's liberation"); !ok || it.ID != "artifact_suit_Rana_2" {
		t.Fatalf("en name lookup failed: %+v %v", it, ok)
	}
	if _, ok := lookupGMItem(rows, "不存在的东西"); ok {
		t.Fatal("unexpected partial match")
	}
	if gmInstanceKind("artifact") != "Artifact" || gmInstanceKind("suit") != "BattleSuit" || gmInstanceKind("equip") != "Equipment" || gmInstanceKind("item") != "" {
		t.Fatal("kind mapping mismatch")
	}
}

func TestGMGiveArtifactByName(t *testing.T) {
	s := gachaFixture(t)
	h := s.GMHandler()
	body := strings.NewReader(`{"id":"蒂雅的解放","count":1}`)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/give", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("gm give status=%d body=%s", rec.Code, rec.Body.String())
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, artRaw, err := loginModule(blocks, 7)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range gachaEntriesOf(artRaw) {
		for _, f := range mustFields(e.Data) {
			if f.Num == 2 && f.Wire == 2 && protoStringField(f.Data, 2) == "artifact_suit_Rana_2" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("artifact instance not added to module 7")
	}
	inv, err := Inventory(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range inv {
		if it.ID == "artifact_suit_Rana_2" {
			t.Fatalf("artifact leaked into stackable inventory: %+v", it)
		}
	}
}

func TestGMGiveEquipmentUsesInstanceKindRegardlessOfNumericType(t *testing.T) {
	s := gachaFixture(t)
	h := s.GMHandler()
	body := strings.NewReader(`{"id":"equip_armor_destory2set_T4_LGD","type":"2","count":1}`)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/give", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("gm give equipment status=%d body=%s", rec.Code, rec.Body.String())
	}
	_, blocks, err := splitBlk2(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	_, _, equipRaw, err := loginModule(blocks, 8)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range gachaEntriesOf(equipRaw) {
		state := gachaBytes(e.Data, 2)
		if protoStringField(state, 2) == "equip_armor_destory2set_T4_LGD" && protoStringField(state, 4) == "Equipment" {
			found = true
		}
	}
	if !found {
		t.Fatal("equipment instance not added to module 8")
	}
	inv, err := Inventory(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range inv {
		if it.ID == "equip_armor_destory2set_T4_LGD" {
			t.Fatalf("equipment leaked into stackable inventory: %+v", it)
		}
	}
}

func TestGMMailArtifactByName(t *testing.T) {
	s := gachaFixture(t)
	h := s.GMHandler()
	payload, _ := json.Marshal(map[string]any{
		"title": "GM 神器",
		"items": []map[string]any{{"id": "蒂雅的解放", "count": 1}},
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mail", strings.NewReader(string(payload))))
	if rec.Code != http.StatusOK {
		t.Fatalf("gm mail status=%d body=%s", rec.Code, rec.Body.String())
	}
	mails, err := Mails(s.loginBody)
	if err != nil {
		t.Fatal(err)
	}
	if len(mails) == 0 {
		t.Fatal("no mail created")
	}
	var got *MailItem
	for i := range mails {
		if mails[i].Title != "GM 神器" {
			continue
		}
		for j := range mails[i].Items {
			got = &mails[i].Items[j]
		}
	}
	if got == nil || got.ID != "artifact_suit_Rana_2" || got.Type != "Artifact" || got.Count != 1 {
		t.Fatalf("unexpected attachment: %+v", got)
	}
}

func TestGMMaxCountRules(t *testing.T) {
	if got := gmMaxCount("artifact", "artifact"); got != 1 {
		t.Fatalf("artifact max=%d want 1", got)
	}
	if got := gmMaxCount("suit", "Offense"); got != 1 {
		t.Fatalf("battle suit max=%d want 1", got)
	}
	if got := gmMaxCount("equip", "equip"); got != 1 {
		t.Fatalf("equipment max=%d want 1", got)
	}
	if got := gmMaxCount("item", "ErosAccessory"); got != 1 {
		t.Fatalf("accessory max=%d want 1", got)
	}
	if got := gmMaxCount("item", "Gold"); got != gmMaterialMaxCount {
		t.Fatalf("gold max=%d want %d", got, gmMaterialMaxCount)
	}
	if gmMaterialMaxCount != 10_000_000 {
		t.Fatalf("material max=%d want 10000000", gmMaterialMaxCount)
	}
}

func TestGMPagePaginationLayout(t *testing.T) {
	wants := []string{
		"var PAGE=20;",
		"#pager{display:grid;grid-template-columns:repeat(11,46px)",
		".pg{width:46px;min-width:46px;height:30px;",
		".pg.blank{visibility:hidden}",
		".wrap{max-height:62vh;overflow:auto;",
		"function pagerWindow(cur,n)",
		"if(box.children.length!==11)",
		"if(n>7) start=Math.min(Math.max(1,cur-3),n-6);",
	}
	for _, want := range wants {
		if !strings.Contains(gmPage, want) {
			t.Fatalf("GM page missing pagination rule %q", want)
		}
	}
	if strings.Contains(gmPage, "var PAGE=200;") || strings.Contains(gmPage, "pageList(") {
		t.Fatal("GM page still contains old pagination")
	}
}

func TestGMGiveRejectsOverLimit(t *testing.T) {
	s := gachaFixture(t)
	h := s.GMHandler()
	cases := []struct {
		body string
		max  string
	}{
		{`{"id":"artifact_suit_Rana_2","count":2}`, "max 1"},
		{`{"id":"gold","count":10000001}`, "max 10000000"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/give", strings.NewReader(c.body)))
		if rec.Code == http.StatusOK {
			t.Fatalf("over-limit give accepted: %s", c.body)
		}
		if !strings.Contains(rec.Body.String(), c.max) {
			t.Fatalf("error body %q missing %q", rec.Body.String(), c.max)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/give", strings.NewReader(`{"id":"gold","count":10000000}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("gold 10m give failed: %d %s", rec.Code, rec.Body.String())
	}
}
