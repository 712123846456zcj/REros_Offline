package offline

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"
)

// 本地 Erolabs SDK 模拟（完全离线）。
//
// 原版客户端初始化 Erolabs SDK 时先拉 conf/v2/config 选 login 端点，再查
// /api/v2/checkLoginUrl 并兑换 token；外网断开时这些域名（ocf.ebuajk.com、
// ocf.tujauto.com、sadpki-portal-v2.ebuajk.com）解析失败，SDK 抛
// Init_InvalidConfig → ThirdPartyServiceAuthorizeFailedException →
// SERVICE_AUTHORIZE_FAILED。启动器把本地 Low 的 EROLABS_SDK_DOMAIN_V2
// （DES-CBC/PKCS7 加密的 APIConfig JSON）指向本机 8080 后，这些请求全部落到这里。
//
// 响应形状来自 归档/captures/startup.flows（2026-12-23 抓包）：
//   - GET  /conf/v2/config → {"config":[...],"login":[...]}
//   - GET  /api/v2/checkLoginUrl → 200 空 body
//   - POST /api/v2/token/access → {"status":"SUCCESS","data":{"userId","accessToken","refreshToken"}}
//   - GET  /api/v2/user → {"status":"SUCCESS","data":{"userId","coins","guest"},"serverTime"}
//   - GET  /api/v2/user/games/status/16 → {"status":"SUCCESS","data":{"isBound":false,"gameAccount":""},"serverTime"}

const (
	sdkConfigPath     = "/conf/v2/config"
	sdkCheckLoginPath = "/api/v2/checkLoginUrl"
	sdkTokenAccess    = "/api/v2/token/access"
	sdkGameStatusPath = "/api/v2/user/games/status/16"
)

func loopbackOnly(w http.ResponseWriter, r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		http.Error(w, "local SDK endpoint", http.StatusForbidden)
		return false
	}
	return true
}

// sdkLocalBase 返回本次请求的本机基础地址（用于把 APIConfig 指回自己）。
func sdkLocalBase(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1:8080"
	}
	return scheme + "://" + host
}

func (s *Server) handleSDKConfig(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := sdkLocalBase(r)
	cfg := map[string][]string{
		"config": {base + sdkConfigPath},
		"login":  {base},
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(cfg)
	s.log.Info("sdk mock config", "base", base)
}

func (s *Server) handleSDKCheckLoginURL(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
}

// sdkJWT 生成不验签的占位 JWT（payload 与线上同字段；客户端只解码 payload）。
func sdkJWT(sub, userID, deviceID string, now time.Time, ttl time.Duration) string {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"RS256"}`))
	claims := map[string]any{
		"sub":       sub,
		"token_id":  randomHex(16),
		"device_id": deviceID,
		"user_id":   userID,
		"provider":  "Erolabs",
		"game_id":   "16",
		"iat":       now.Unix(),
		"exp":       now.Add(ttl).Unix(),
	}
	payload, _ := json.Marshal(claims)
	sig := make([]byte, 256)
	_, _ = rand.Read(sig)
	return header + "." + enc.EncodeToString(payload) + "." + enc.EncodeToString(sig)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return strings.ToLower(hexEncode(b))
}

func hexEncode(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2] = digits[v>>4]
		out[i*2+1] = digits[v&0x0f]
	}
	return string(out)
}

// sdkLocalUserID 优先取当前本地档的 Erolabs 身份 id，缺省返回固定占位。
func (s *Server) sdkLocalUserID() string {
	if u, err := s.currentSDKWallet(); err == nil && u.UserID != "" {
		return u.UserID
	}
	return "ER-OFFLINE"
}

type sdkTokenData struct {
	UserID       string `json:"userId"`
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
}

func (s *Server) handleSDKTokenAccess(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	now := time.Now()
	uid := s.sdkLocalUserID()
	device := randomHex(20)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "SUCCESS",
		"data": sdkTokenData{
			UserID:       uid,
			AccessToken:  sdkJWT("at", uid, device, now, 24*time.Hour),
			RefreshToken: sdkJWT("rt", uid, device, now, 90*24*time.Hour),
		},
	})
	s.log.Info("sdk mock token access", "user", uid)
}

func (s *Server) handleSDKGameStatus(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":     "SUCCESS",
		"data":       map[string]any{"isBound": false, "gameAccount": ""},
		"serverTime": time.Now().UnixMilli(),
	})
}
