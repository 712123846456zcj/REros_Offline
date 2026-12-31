package offline

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sdkRequest(t *testing.T, h http.Handler, method, path, remote string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, nil)
	r.Host = "127.0.0.1:8080"
	r.RemoteAddr = remote
	h.ServeHTTP(w, r)
	return w
}

func TestSDKMockConfigPointsAtLocalHost(t *testing.T) {
	s := passFixture(t, false)
	h := s.Handler()
	w := sdkRequest(t, h, http.MethodGet, sdkConfigPath, "127.0.0.1:53000")
	if w.Code != http.StatusOK {
		t.Fatalf("config status = %d, want 200", w.Code)
	}
	if w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected config response headers")
	}
	var cfg struct {
		Config []string `json:"config"`
		Login  []string `json:"login"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("config body: %v", err)
	}
	if len(cfg.Config) != 1 || cfg.Config[0] != "http://127.0.0.1:8080"+sdkConfigPath {
		t.Fatalf("config = %v", cfg.Config)
	}
	if len(cfg.Login) != 1 || cfg.Login[0] != "http://127.0.0.1:8080" {
		t.Fatalf("login = %v", cfg.Login)
	}
	if w := sdkRequest(t, h, http.MethodGet, sdkConfigPath, "198.51.100.1:443"); w.Code != http.StatusForbidden {
		t.Fatalf("remote config status = %d, want 403", w.Code)
	}
	if w := sdkRequest(t, h, http.MethodPost, sdkConfigPath, "127.0.0.1:53000"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST config status = %d, want 405", w.Code)
	}
}

func TestSDKMockCheckLoginURL(t *testing.T) {
	s := passFixture(t, false)
	h := s.Handler()
	w := sdkRequest(t, h, http.MethodGet, sdkCheckLoginPath, "127.0.0.1:53000")
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Fatalf("checkLoginUrl = %d / %q, want 200 empty", w.Code, w.Body.String())
	}
	if w := sdkRequest(t, h, http.MethodGet, sdkCheckLoginPath, "198.51.100.1:443"); w.Code != http.StatusForbidden {
		t.Fatalf("remote checkLoginUrl status = %d, want 403", w.Code)
	}
}

func TestSDKMockTokenAccess(t *testing.T) {
	s := passFixture(t, false)
	s.sdkPlayerJSON = []byte(`{"identities":{"erolabs":{"id":"LocalOne","mode":"email"}}}`)
	h := s.Handler()
	if w := sdkRequest(t, h, http.MethodGet, sdkTokenAccess, "127.0.0.1:53000"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET token/access status = %d, want 405", w.Code)
	}
	w := sdkRequest(t, h, http.MethodPost, sdkTokenAccess, "127.0.0.1:53000")
	if w.Code != http.StatusOK {
		t.Fatalf("token/access status = %d, want 200", w.Code)
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			UserID       string `json:"userId"`
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("token/access body: %v", err)
	}
	if resp.Status != "SUCCESS" || resp.Data.UserID != "LocalOne" {
		t.Fatalf("token/access = %+v", resp)
	}
	for sub, token := range map[string]string{"at": resp.Data.AccessToken, "rt": resp.Data.RefreshToken} {
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			t.Fatalf("%s token is not a JWT: %q", sub, token)
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatalf("%s payload: %v", sub, err)
		}
		var claims map[string]any
		if err := json.Unmarshal(payload, &claims); err != nil {
			t.Fatalf("%s claims: %v", sub, err)
		}
		if claims["sub"] != sub || claims["user_id"] != "LocalOne" || claims["provider"] != "Erolabs" || claims["game_id"] != "16" {
			t.Fatalf("%s claims = %v", sub, claims)
		}
	}
}

func TestSDKMockGameStatus(t *testing.T) {
	s := passFixture(t, false)
	h := s.Handler()
	w := sdkRequest(t, h, http.MethodGet, sdkGameStatusPath, "127.0.0.1:53000")
	if w.Code != http.StatusOK {
		t.Fatalf("game status code = %d, want 200", w.Code)
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			IsBound     bool   `json:"isBound"`
			GameAccount string `json:"gameAccount"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("game status body: %v", err)
	}
	if resp.Status != "SUCCESS" || resp.Data.IsBound {
		t.Fatalf("game status = %+v", resp)
	}
}
