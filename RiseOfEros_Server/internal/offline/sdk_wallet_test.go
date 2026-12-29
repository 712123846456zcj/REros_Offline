package offline

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

func TestSDKWalletActiveProfile(t *testing.T) {
	s := passFixture(t, false)
	s.sdkPlayerJSON = []byte(`{"identities":{"erolabs":{"id":"LocalOne","mode":"email"}}}`)
	h := s.Handler()
	check := func(want sdkWalletUser) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, sdkWalletPath, nil)
		r.RemoteAddr = "127.0.0.1:53425"
		w := httptest.NewRecorder()
		before := time.Now().UnixMilli()
		h.ServeHTTP(w, r)
		var got sdkWalletResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("wallet response: status %d: %v", w.Code, err)
		}
		if w.Code != http.StatusOK || got.Status != "SUCCESS" || got.Data != want || got.ServerTime < before || got.ServerTime > time.Now().UnixMilli() {
			t.Fatalf("wallet = %+v (HTTP %d), want success and %+v", got, w.Code, want)
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/json" {
			t.Fatal("unexpected wallet response headers")
		}
	}
	check(sdkWalletUser{UserID: "LocalOne", Coins: 200000})
	oldLogin := s.loginBody
	var err error
	s.loginBody, _, err = GiveItem(s.loginBody, "ecoin", "Ecoin", -200000)
	if err != nil {
		t.Fatal(err)
	}
	s.sdkPlayerJSON = []byte(`{"identities":{"erolabs":{"id":"LocalTwo","mode":"guest"}}}`)
	check(sdkWalletUser{UserID: "LocalTwo", Guest: true})
	s.loginBody, _, err = GiveItem(oldLogin, "ecoin", "Ecoin", -1380)
	if err != nil {
		t.Fatal(err)
	}
	s.sdkPlayerJSON = []byte(`{"identities":{"erolabs":{"id":"LocalOne","mode":"email"}}}`)
	check(sdkWalletUser{UserID: "LocalOne", Coins: 198620})
}

func TestSDKWalletInvalidBalances(t *testing.T) {
	item := func(kind string, count uint64) []byte {
		return pbwire.AppendBytes(nil, 1, gachaEntry("ecoin", itemMsg("ecoin", kind, count)))
	}
	for name, entries := range map[string][]byte{
		"duplicate": append(item("Ecoin", 1), item("Ecoin", 2)...),
		"wire":      {0x0a, 0x01, 0xff},
		"type":      item("Gem", 1),
		"overflow":  item("Ecoin", math.MaxInt32+1),
	} {
		t.Run(name, func(t *testing.T) {
			login := pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 2, pbwire.AppendBytes(nil, 3, entries)))
			if got, err := sdkWalletCoins(login); err == nil {
				t.Fatalf("invalid wallet returned %d without error", got)
			}
		})
	}
}

func TestServiceTokenReturnsSDKLoginResult(t *testing.T) {
	s := passFixture(t, false)
	s.sdkLoginJSON = []byte(`{"access_token":"offline","expires_in":86399,"refresh_token":"refresh","token_type":"Bearer"}`)
	h := s.Handler()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/service/token", strings.NewReader(`{"service_token":"secret"}`))
	r.RemoteAddr = "127.0.0.1:51000"
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"access_token":"offline"`) {
		t.Fatalf("body = %q", w.Body.String())
	}
}

func TestSDKWalletLocalAndPrivate(t *testing.T) {
	s := passFixture(t, false)
	var log bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&log, nil))
	h := s.Handler()
	for _, tc := range []struct {
		method, path, remote string
		status               int
	}{
		{http.MethodGet, sdkWalletPath, "198.51.100.1:443", http.StatusForbidden},
		{http.MethodPost, sdkWalletPath, "[::1]:51000", http.StatusMethodNotAllowed},
		{http.MethodGet, sdkWalletPath, "[::1]:51000", http.StatusServiceUnavailable},
		{http.MethodPost, "/account/v2/erolabs/login", "[::1]:51000", http.StatusOK},
		{http.MethodPost, "/service/token", "[::1]:51000", http.StatusOK},
		{http.MethodGet, "/player", "[::1]:51000", http.StatusOK},
		{http.MethodGet, "/purchase/v3/erolabs/orders/unfinished", "[::1]:51000", http.StatusOK},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, tc.path+"?q=secret-query", strings.NewReader("secret-body"))
		r.RemoteAddr = tc.remote
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		r.Header.Set("Authorization", "Bearer secret-header")
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s %s: HTTP %d, want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
	for _, secret := range []string{"secret-query", "secret-header", hex.EncodeToString([]byte("secret-body"))} {
		if strings.Contains(log.String(), secret) {
			t.Fatal("SDK request data was logged")
		}
	}
}
