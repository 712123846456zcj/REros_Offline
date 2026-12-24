package main

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func part(n int, b []byte) []byte { return pbwire.AppendBytes(nil, n, b) }
func text(n int, s string) []byte { return part(n, []byte(s)) }
func num(n int, v uint64) []byte  { return pbwire.AppendUvarint(nil, n, v) }
func join(parts ...[]byte) []byte {
	var b []byte
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}
func item(id, kind string, count uint64) []byte {
	return join(text(1, id), text(2, kind), num(3, count))
}
func entry(id string, payload []byte) []byte { return part(1, join(text(1, id), part(2, payload))) }
func block(n int, payload []byte) []byte     { return part(2, part(n, payload)) }
func poolBlock(tickets, luck uint64, counter string) []byte {
	return block(6, entry(poolID, join(part(9, item(luckID, "Luck", luck)), text(10, counter), part(11, item(ticketID, "GachaTicket", tickets)))))
}

func TestUIOverHTTPS(t *testing.T) {
	const id = "artifact_test"
	const instance = "instance-test"
	owned := join(text(1, instance), text(2, id), text(4, "Artifact"))
	stage := join(text(1, "MainStageEasy0102"), num(2, 1), part(3, num(1, 1)), part(3, num(1, 1)), part(3, num(1, 1)), num(4, 1))
	chapter := join(text(1, "MainEasy1"), part(3, stage))
	campaign := block(11, entry("Easy", part(1, chapter)))
	writes := make(chan struct{}, 4)
	backend := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login" && r.Method == http.MethodGet:
			tickets, luck, counter := uint64(1), uint64(10003), poolID+":2"
			var gear []byte
			if len(writes) > 0 {
				tickets, luck, counter = 0, 10004, poolID+":3"
				gear = block(7, entry(instance, owned))
			}
			inv := block(3, join(entry(ticketID, item(ticketID, "GachaTicket", tickets)), entry(luckID, item(luckID, "Luck", luck))))
			_, _ = w.Write(part(2, join(inv, campaign, poolBlock(tickets, luck, counter), gear)))
		case r.URL.Path == "/gacha/play" && r.Method == http.MethodPost:
			body, err := io.ReadAll(r.Body)
			m := decode(body)
			if err != nil || m.text(1) != poolID || m.text(2) != unitID || m.text(3) != poolID+":2" {
				t.Error("unexpected draw request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			writes <- struct{}{}
			main := join(part(1, part(1, item(id, "Artifact", 1))), part(2, part(2, owned)))
			bonus := part(1, part(1, item(luckID, "Luck", 1)))
			_, _ = w.Write(join(part(1, part(1, join(part(1, main), part(1, bonus)))), poolBlock(0, 10004, poolID+":3"), num(4, 104), num(5, 1)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer backend.Close()
	root := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(root, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: backend.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newAPI("https://192.0.2.1:8443", root); err == nil {
		t.Fatal("non-loopback endpoint accepted")
	}
	api, err := newAPI(backend.URL, root)
	if err != nil {
		t.Fatal(err)
	}
	u := &testUI{api: api, listen: "127.0.0.1:8093", token: randomToken()}
	call := func(method, action, token string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"action": {action}, "token": {token}}
		r := httptest.NewRequest(method, "http://"+u.listen+"/", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		u.ServeHTTP(w, r)
		return w
	}
	w := call(http.MethodGet, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "10003") || !u.ready || !u.state.canDraw() || u.state.Stars != 3 {
		t.Fatalf("initial state: status %d, %s", w.Code, u.problem)
	}
	if w = call(http.MethodPost, "draw", "bad token"); w.Code != 403 {
		t.Fatalf("invalid token status: %d", w.Code)
	}
	if w = call(http.MethodPost, "refresh", u.token); w.Code != 303 || len(writes) != 0 {
		t.Fatalf("refresh mutated backend or failed: %d", w.Code)
	}
	token := u.token
	if w = call(http.MethodPost, "draw", token); w.Code != 303 || !u.verified || u.state.Pool != (balance{0, 10004}) {
		t.Fatalf("draw verification: status %d, %s", w.Code, u.problem)
	}
	if w = call(http.MethodPost, "draw", token); w.Code != 403 || len(writes) != 1 {
		t.Fatalf("duplicate submit: %d, writes=%d", w.Code, len(writes))
	}
	w = call(http.MethodGet, "", "")
	if !strings.Contains(w.Body.String(), id) || !strings.Contains(w.Body.String(), "10004") {
		t.Fatal("result not rendered")
	}
}
