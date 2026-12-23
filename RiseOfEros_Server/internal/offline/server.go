package offline

import (
	"bytes"
	"compress/gzip"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// UID 是离线模式下固定的玩家 UID（源自抓包 yaha_full seq25 的 jwt.aud）。
const UID = "SKFY2PTDUQOJ6FZPGICG7DZGZU"

// Server 是离线回放面：把抓包得到的原版响应按路径重放，并持久化玩家存档。
type Server struct {
	log      *slog.Logger
	stateDir string

	mu           sync.Mutex
	storageState []byte // 合并后的玩家存储（storage 消息：repeated key/value）
	cleared      bool   // 是否已提交过 1-1 战斗结果（PATCH /stage/{id}）
	cleared102   bool   // 是否已提交过 1-2 战斗结果（PATCH /stage/MainStageEasy0102）
	gachaCount   int    // /gacha/play 调用次数（决定回放第几发的响应）

	loginBody              []byte            // 已把 #1 字段替换为本地签发 jwt 的 /login 响应
	battleStatusBody       []byte            // GET /battle_status 响应（空 protobuf）
	stageBody              []byte            // POST /stage 响应（关卡令牌，默认/回退）
	stageUpdateBody        []byte            // PATCH /stage/{id} 响应（战斗数据，默认/回退）
	teamSetBody            []byte            // POST /team/set 响应
	teamSetEasy0102Body    []byte            // POST /team/set 响应（1-2 教学进度）
	stageStartByID         map[string][]byte // stageId → POST /stage 响应
	stageUpdateByID        map[string][]byte // stageId → PATCH /stage/{id} 响应
	partialBody            []byte            // GET /player/partial 响应（按 proj 的投影数据）
	partialAfterBody       []byte            // GET /player/partial 响应：1-1 通关后的投影数据（E22）
	partialAfterGachaBody  []byte            // GET /player/partial 响应：抽卡后的投影数据（E23）
	partialAfterGacha2Body []byte            // GET /player/partial 响应：1-2/ Avg01B 通关后的投影数据（E23）
	postGachaStorage       []byte            // 抽卡后客户端应写回的 storage 块（含 TUTORIAL 的 "1-2" 标记）
	gachaPlayBody          []byte            // POST /gacha/play 第 1 发响应（E23）
	gachaPlay2Body         []byte            // POST /gacha/play 第 2 发响应（E23）
	gachaProbBody          []byte            // GET /gacha/probability/* 响应（E23）
	playerCountsBody       []byte            // POST /player/counts 响应（E23）
	missionRewardBody      []byte            // POST /player/mission/reward 响应（E23）
	storageBody            []byte
	timeBody               []byte
	infoJSON               []byte
	globalJSON             []byte
	sdkLoginJSON           []byte
	sdkPlayerJSON          []byte
	productsJSON           []byte
	items                  []ItemRow // GM 物品表（data/tables/items.csv）
}

// New 从 dataDir/replay 载入回放数据。
func New(dataDir string, log *slog.Logger) (*Server, error) {
	s := &Server{log: log, stateDir: filepath.Join(dataDir, "state")}
	replay := filepath.Join(dataDir, "replay")
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(replay, name))
		if err != nil {
			return nil
		}
		return b
	}
	s.loginBody = read("login.proto")
	s.battleStatusBody = read("battle_status.proto")
	s.stageBody = read("stage_start.proto")
	s.stageUpdateBody = read("stage_avg01a.proto")
	s.teamSetBody = read("team_set.proto")
	s.teamSetEasy0102Body = read("team_set_easy0102.proto")
	s.stageStartByID = map[string][]byte{
		"MainStageAvg01A":   s.stageBody,
		"MainStageEasy0101": read("stage_start_easy0101.proto"),
		"MainStageEasy0102": read("stage_start_easy0102.proto"),
		"MainStageAvg01B":   read("stage_start_avg01b.proto"),
	}
	s.stageUpdateByID = map[string][]byte{
		"MainStageAvg01A":   s.stageUpdateBody,
		"MainStageEasy0101": read("stage_easy0101.proto"),
		"MainStageEasy0102": read("stage_easy0102.proto"),
		"MainStageAvg01B":   read("stage_avg01b.proto"),
	}
	s.partialBody = read("player_partial.proto")
	s.partialAfterBody = read("player_partial_after.proto")
	s.partialAfterGachaBody = read("player_partial_after_gacha29.proto")
	s.partialAfterGacha2Body = read("player_partial_after_gacha2.proto")
	s.postGachaStorage = read("storage_gacha_entry.proto")
	s.gachaPlayBody = read("gacha_play.proto")
	s.gachaPlay2Body = read("gacha_play2.proto")
	s.gachaProbBody = read("gacha_probability_resident.proto")
	s.playerCountsBody = read("player_counts.proto")
	s.missionRewardBody = read("mission_reward.proto")
	s.storageBody = read("storage.proto")
	s.timeBody = read("time.proto")
	s.infoJSON = read("info.json")
	s.globalJSON = read("global_storage.json")
	s.sdkLoginJSON = read("sdk_login.json")
	s.sdkPlayerJSON = read("sdk_player.json")
	s.productsJSON = read("products.json")
	if len(s.loginBody) == 0 {
		return nil, fmt.Errorf("replay data missing: %s", filepath.Join(replay, "login.proto"))
	}
	if b, err := os.ReadFile(filepath.Join(s.stateDir, "storage.proto")); err == nil && len(b) > 0 {
		s.storageState = b
	}
	s.loadProgress()
	// GM 改动后的登录快照（data/state/login.proto）优先于回放原件。
	if b, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto")); err == nil && len(b) > 0 {
		s.loginBody = b
	}
	if err := s.initToken(); err != nil {
		return nil, err
	}
	return s, nil
}

// initToken 用抓到的 SDK access_token 现签一个外层 HS256 jwt，并写进 /login 响应的 #1 字段。
func (s *Server) initToken() error {
	var sl struct {
		AccessToken string `json:"access_token"`
	}
	if len(s.sdkLoginJSON) > 0 {
		_ = json.Unmarshal(s.sdkLoginJSON, &sl)
	}
	jti := make([]byte, 64)
	if _, err := rand.Read(jti); err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]string{
		"aud": UID,
		"jti": base64.StdEncoding.EncodeToString(jti),
		"xpt": sl.AccessToken,
	})
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) +
		"." + base64.RawURLEncoding.EncodeToString(payload)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(unsigned))
	token := unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	if nb, ok := pbwire.ReplaceBytes(s.loginBody, 1, []byte("jwt:"+token)); ok {
		s.loginBody = nb
	} else {
		s.log.Warn("login.proto 未找到 #1 字段，沿用原始 token")
	}
	s.log.Info("offline token issued", "uid", UID, "has_sdk_token", sl.AccessToken != "")
	return nil
}

// Handler 返回离线回放面的路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		body := s.loginBody
		s.mu.Unlock()
		writeProto(w, body)
	})
	mux.HandleFunc("/player/storage", s.handleStorage)
	mux.HandleFunc("/time", func(w http.ResponseWriter, r *http.Request) {
		writeProto(w, s.timeBody)
	})
	mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
		// 把 time 字段换成当前时间。
		var m map[string]any
		if json.Unmarshal(s.infoJSON, &m) == nil {
			m["time"] = time.Now().Unix()
			if b, err := json.Marshal(m); err == nil {
				writeJSON(w, b)
				return
			}
		}
		writeJSON(w, s.infoJSON)
	})
	mux.HandleFunc("/global_storage", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.globalJSON)
	})
	mux.HandleFunc("/account/v2/erolabs/login", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.sdkLoginJSON)
	})
	mux.HandleFunc("/player", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.sdkPlayerJSON)
	})
	mux.HandleFunc("/purchase/v3/products_by_language", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.productsJSON)
	})
	// 新手教程关卡链（E19）。
	mux.HandleFunc("/battle_status", func(w http.ResponseWriter, r *http.Request) {
		writeProto(w, s.battleStatusBody)
	})
	mux.HandleFunc("/stage", func(w http.ResponseWriter, r *http.Request) {
		// 请求体 #3 是 stageId（如 MainStageEasy0101），按它选回放响应（E19/E21）。
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		id := protoStringField(body, 3)
		if b, ok := s.stageStartByID[id]; ok && len(b) > 0 {
			writeProto(w, b)
			return
		}
		writeProto(w, s.stageBody)
	})
	mux.HandleFunc("/stage/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/stage/")
		if r.Method == http.MethodPatch {
			// PATCH = 战斗结果提交；之后 /player/partial 返回通关态投影（E22）。
			s.mu.Lock()
			s.cleared = true
			if id == "MainStageEasy0102" {
				s.cleared102 = true
			}
			s.mu.Unlock()
			s.saveProgress()
		}
		if b, ok := s.stageUpdateByID[id]; ok && len(b) > 0 {
			writeProto(w, b)
			return
		}
		writeProto(w, s.stageUpdateBody)
	})
	// 编队设置（E21）。
	mux.HandleFunc("/team/set", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(s.tutorialFlags(), "1-2") && len(s.teamSetEasy0102Body) > 0 {
			writeProto(w, s.teamSetEasy0102Body)
			return
		}
		writeProto(w, s.teamSetBody)
	})
	// 抽卡（E23）：按调用次数回放第 1/2 发结果；抽卡成功即把教学状态推进到 1-2（线上由客户端 PUT 写回）。
	mux.HandleFunc("/gacha/play", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.gachaCount++
		body := s.gachaPlayBody
		if s.gachaCount > 1 && len(s.gachaPlay2Body) > 0 {
			body = s.gachaPlay2Body
		}
		merged := s.storageState
		if len(s.postGachaStorage) > 0 {
			merged = mergeStorage(s.storageState, s.postGachaStorage)
			s.storageState = merged
		}
		s.mu.Unlock()
		if len(s.postGachaStorage) > 0 {
			s.saveState(merged)
		}
		s.saveProgress()
		writeProto(w, body)
	})
	mux.HandleFunc("/gacha/probability/", func(w http.ResponseWriter, r *http.Request) {
		writeProto(w, s.gachaProbBody)
	})
	// 玩家计数/任务奖励（E23）。
	mux.HandleFunc("/player/counts", func(w http.ResponseWriter, r *http.Request) {
		writeProto(w, s.playerCountsBody)
	})
	mux.HandleFunc("/player/mission/reward", func(w http.ResponseWriter, r *http.Request) {
		writeProto(w, s.missionRewardBody)
	})
	// 大厅进入章节时的投影数据（E20）；按教学进度返回通关态投影（E22/E23），避免教程循环。
	mux.HandleFunc("/player/partial", func(w http.ResponseWriter, r *http.Request) {
		flags := s.tutorialFlags()
		switch {
		case strings.Contains(flags, "1-2") && s.isCleared102() && len(s.partialAfterGacha2Body) > 0:
			writeProto(w, s.partialAfterGacha2Body)
		case strings.Contains(flags, "1-2") && len(s.partialAfterGachaBody) > 0:
			writeProto(w, s.partialAfterGachaBody)
		case s.isCleared() || strings.Contains(flags, "GachaOnce"):
			writeProto(w, s.partialAfterBody)
		default:
			writeProto(w, s.partialBody)
		}
	})
	// 蜜室/角色胶片解锁等 POST（E24）：暂无抓包响应，先回最近一份玩家快照（任务领奖 seq45），
	// 至少让客户端解析成功（空 body 会被判成「资料已更新」）。
	mux.HandleFunc("/player/character/", func(w http.ResponseWriter, r *http.Request) {
		body := s.missionRewardBody
		if len(body) == 0 {
			body = s.gachaPlay2Body
		}
		writeProto(w, body)
	})
	// 门户（Erolabs 登录页）最小占位。
	mux.HandleFunc("/api/v2/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"ok"}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		if r.Method == http.MethodGet || r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete || r.Method == http.MethodPatch {
			s.log.Info("offline api", "method", r.Method, "host", r.Host, "path", r.URL.Path,
				"query", r.URL.RawQuery, "len", r.ContentLength, "ua", r.Header.Get("User-Agent"),
				"hdrs", headerSummary(r.Header))
		}
		mux.ServeHTTP(w, r)
		_ = start
	})
}

// tutorialFlags 返回存档中 TUTORIAL_FLAG_DATA 解码后的可读文本（用于判断教学步进）。
func (s *Server) tutorialFlags() string {
	s.mu.Lock()
	state := s.storageState
	s.mu.Unlock()
	return tutorialFlagsOf(state)
}

func (s *Server) isCleared() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cleared
}

func (s *Server) isCleared102() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cleared102
}

// tutorialFlagsOf 从 storage 消息里取 TUTORIAL_FLAG_DATA 的值并 base64 解码。
// 值格式：'!' + 一个标记字节 + base64 文本（E21/E22）。
func tutorialFlagsOf(state []byte) string {
	vals, _, err := decodeStorageEntries(state)
	if err != nil {
		return ""
	}
	v := vals["TUTORIAL_FLAG_DATA"]
	if len(v) < 3 || v[0] != '!' {
		return ""
	}
	s := string(v[2:])
	if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
		return string(raw)
	}
	if raw, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return string(raw)
	}
	return ""
}

// mergeStorage 把 PUT 请求体中的存储条目按 key 覆盖/追加进现有存储。
// 存储消息结构：repeated Entry field 1 { string key = 1; bytes value = 2; }。
func mergeStorage(cur, put []byte) []byte {
	vals, keys, err := decodeStorageEntries(cur)
	if err != nil {
		vals, keys = map[string][]byte{}, nil
	}
	pv, pk, err := decodeStorageEntries(put)
	if err != nil {
		return put
	}
	for _, k := range pk {
		if _, ok := vals[k]; !ok {
			keys = append(keys, k)
		}
		vals[k] = pv[k]
	}
	var out []byte
	for _, k := range keys {
		var e []byte
		e = pbwire.AppendBytes(e, 1, []byte(k))
		e = pbwire.AppendBytes(e, 2, vals[k])
		out = pbwire.AppendBytes(out, 1, e)
	}
	return out
}

func decodeStorageEntries(b []byte) (map[string][]byte, []string, error) {
	fields, err := pbwire.Decode(b)
	if err != nil {
		return nil, nil, err
	}
	vals := map[string][]byte{}
	var keys []string
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		ef, err := pbwire.Decode(f.Data)
		if err != nil {
			continue
		}
		var key string
		var val []byte
		for _, e := range ef {
			switch e.Num {
			case 1:
				key = string(e.Data)
			case 2:
				val = e.Data
			}
		}
		if key == "" {
			continue
		}
		if _, ok := vals[key]; !ok {
			keys = append(keys, key)
		}
		vals[key] = val
	}
	return vals, keys, nil
}

func (s *Server) handleStorage(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		body := s.storageState
		if body == nil {
			body = s.storageBody
		}
		s.mu.Unlock()
		writeProto(w, body)
	case http.MethodPut, http.MethodPost:
		raw, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(raw) > 2 && raw[0] == 0x1f && raw[1] == 0x8b {
			if gz, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
				if dec, err := io.ReadAll(gz); err == nil {
					raw = dec
				}
				_ = gz.Close()
			}
		}
		s.mu.Lock()
		s.storageState = mergeStorage(s.storageState, raw)
		merged := s.storageState
		s.mu.Unlock()
		s.saveState(merged)
		writeProto(w, nil)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// saveState 把最新存档写到 data/state/storage.proto。
func (s *Server) saveState(b []byte) {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		s.log.Warn("save state mkdir failed", "err", err)
		return
	}
	if err := os.WriteFile(filepath.Join(s.stateDir, "storage.proto"), b, 0o644); err != nil {
		s.log.Warn("save state failed", "err", err)
	}
}

// progress 是跨进程持久化的进度标记（教学/关卡/抽卡计数），避免重启后回到旧投影。
type progress struct {
	Cleared    bool `json:"cleared"`
	Cleared102 bool `json:"cleared102"`
	GachaCount int  `json:"gacha_count"`
}

func (s *Server) progressPath() string {
	return filepath.Join(s.stateDir, "progress.json")
}

func (s *Server) loadProgress() {
	b, err := os.ReadFile(s.progressPath())
	if err != nil || len(b) == 0 {
		return
	}
	var p progress
	if json.Unmarshal(b, &p) != nil {
		return
	}
	s.cleared = p.Cleared
	s.cleared102 = p.Cleared102
	s.gachaCount = p.GachaCount
}

func (s *Server) saveProgress() {
	s.mu.Lock()
	p := progress{Cleared: s.cleared, Cleared102: s.cleared102, GachaCount: s.gachaCount}
	s.mu.Unlock()
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		s.log.Warn("save progress mkdir failed", "err", err)
		return
	}
	if b, err := json.Marshal(p); err == nil {
		if err := os.WriteFile(s.progressPath(), b, 0o644); err != nil {
			s.log.Warn("save progress failed", "err", err)
		}
	}
}

func writeProto(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
	if len(b) > 0 {
		_, _ = w.Write(b)
	}
}

func writeJSON(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if len(b) > 0 {
		_, _ = w.Write(b)
	}
}

// protoStringField 取 protobuf 顶层第一个编号为 num 的 length-delimited 字段，按 UTF-8 字符串返回。
func protoStringField(b []byte, num int) string {
	fields, err := pbwire.Decode(b)
	if err != nil {
		return ""
	}
	for _, f := range fields {
		if f.Num == num && f.Wire == 2 {
			return string(f.Data)
		}
	}
	return ""
}

// headerSummary 把请求头压成一行，便于排查客户端发送的协议头。
func headerSummary(h http.Header) string {
	var b strings.Builder
	for k, vs := range h {
		if len(vs) == 0 {
			continue
		}
		v := vs[0]
		if len(v) > 160 {
			v = v[:160] + "…"
		}
		fmt.Fprintf(&b, "%s=%s; ", k, v)
	}
	return b.String()
}

// HostOf 返回请求 Host 去掉端口后的主机名（小写）。
func HostOf(host string) string {
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	return strings.ToLower(host)
}
