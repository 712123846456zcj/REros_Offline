package offline

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ItemRow 是 GM 物品表的一行（来自 SETTINGS_DATASET 导出的 items.csv）。
type ItemRow struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Type   string `json:"type"`
	Rarity string `json:"rarity"`
	NameZH string `json:"name_zh"`
	NameTW string `json:"name_tw"`
	NameEN string `json:"name_en"`
}

// LoadItemTable 读取 data/tables/items.csv（GM 搜索用）。
func (s *Server) LoadItemTable(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	rd := csv.NewReader(f)
	rd.FieldsPerRecord = -1
	rows, err := rd.ReadAll()
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return errors.New("empty item table")
	}
	var out []ItemRow
	for _, r := range rows[1:] {
		if len(r) < 4 {
			continue
		}
		row := ItemRow{ID: r[0], Kind: r[1], Type: r[2], Rarity: r[3]}
		if len(r) > 4 {
			row.NameZH = r[4]
		}
		if len(r) > 5 {
			row.NameTW = r[5]
		}
		if len(r) > 6 {
			row.NameEN = r[6]
		}
		out = append(out, row)
	}
	s.items = out
	return nil
}

// gmInstanceKind 把物品表里的分类 kind 映射成游戏实例 kind（模块 5/7/8 发放用）。
func gmInstanceKind(kind string) string {
	switch kind {
	case "artifact":
		return "Artifact"
	case "suit":
		return "BattleSuit"
	case "equip":
		return "Equipment"
	}
	return ""
}

// lookupGMItem 按 id 或名称（中/繁/英，忽略大小写）在物品表里找一行。
// 先做精确匹配，找不到再做唯一子串匹配。
func lookupGMItem(rows []ItemRow, query string) (ItemRow, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return ItemRow{}, false
	}
	var partial *ItemRow
	partialCount := 0
	for i := range rows {
		it := rows[i]
		if strings.ToLower(it.ID) == q || strings.ToLower(it.NameZH) == q ||
			strings.ToLower(it.NameTW) == q || strings.ToLower(it.NameEN) == q {
			return it, true
		}
		if strings.Contains(strings.ToLower(it.ID), q) || strings.Contains(strings.ToLower(it.NameZH), q) ||
			strings.Contains(strings.ToLower(it.NameTW), q) || strings.Contains(strings.ToLower(it.NameEN), q) {
			partial = &rows[i]
			partialCount++
		}
	}
	if partialCount == 1 {
		return *partial, true
	}
	return ItemRow{}, false
}

// Items 返回已加载的物品表行数（启动日志用）。
func (s *Server) Items() []ItemRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.items
}

// GMHandler 返回 GM 工具面（网页 + JSON API）。
func (s *Server) GMHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/gm", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(gmPage))
	})
	mux.HandleFunc("/api/items", s.gmItems)
	mux.HandleFunc("/api/types", s.gmTypes)
	mux.HandleFunc("/api/kinds", s.gmKinds)
	mux.HandleFunc("/api/inventory", s.gmInventory)
	mux.HandleFunc("/api/give", s.gmGive)
	mux.HandleFunc("/api/mails", s.gmMails)
	mux.HandleFunc("/api/mail", s.gmAddMail)
	mux.HandleFunc("/api/storage", s.gmStorage)
	mux.HandleFunc("/api/gacha/modes", s.gmGachaModes)
	mux.HandleFunc("/api/gacha/mode", s.gmSetGachaMode)
	mux.HandleFunc("/api/offline/account", s.gmOfflineAccount)
	mux.HandleFunc("/api/offline/account/register", s.gmOfflineAccountRegister)
	mux.HandleFunc("/api/offline/account/login", s.gmOfflineAccountLogin)
	mux.HandleFunc("/api/offline/account/nickname", s.gmOfflineAccountNickname)
	mux.HandleFunc("/api/offline/account/delete", s.gmOfflineAccountDelete)
	return mux
}

func (s *Server) gmItems(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	kind := r.URL.Query().Get("kind")
	typ := r.URL.Query().Get("type")
	limit := 200
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 5000 {
		limit = n
	}
	s.mu.Lock()
	items := s.items
	s.mu.Unlock()
	var out []ItemRow
	total := 0
	for _, it := range items {
		if kind != "" && it.Kind != kind {
			continue
		}
		if typ != "" && it.Type != typ {
			continue
		}
		if q != "" && !containsFold(it.ID, q) && !containsFold(it.NameZH, q) && !containsFold(it.NameEN, q) && !containsFold(it.NameTW, q) {
			continue
		}
		total++
		if len(out) < limit {
			out = append(out, it)
		}
	}
	writeJSONObj(w, map[string]any{"total": total, "items": out, "table_size": len(items)})
}

func (s *Server) gmTypes(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	items := s.items
	s.mu.Unlock()
	seen := map[string]bool{}
	var types []string
	for _, it := range items {
		k := it.Kind + ":" + it.Type
		if !seen[k] {
			seen[k] = true
			types = append(types, k)
		}
	}
	writeJSONObj(w, map[string]any{"types": types})
}

func (s *Server) gmKinds(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	items := s.items
	s.mu.Unlock()
	counts := map[string]int{}
	for _, it := range items {
		counts[it.Kind]++
	}
	type kv struct {
		Kind  string `json:"kind"`
		Count int    `json:"count"`
	}
	var out []kv
	for k, v := range counts {
		out = append(out, kv{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	writeJSONObj(w, map[string]any{"kinds": out, "table_size": len(items)})
}

func (s *Server) gmInventory(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	login := s.loginBody
	s.mu.Unlock()
	inv, err := Inventory(login)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSONObj(w, map[string]any{"items": inv})
}

// gmMaterialMaxCount: GM 发放堆叠道具（材料、货币等）的单次上限。
const gmMaterialMaxCount int64 = 10_000_000

// gmMaxCount 按 2026-12-31 GM 规范返回单次发放上限：
//   - 非道具类型（战装/神器/装备/角色等实例类 kind != "item"）= 1
//   - 道具类型中的装扮配件（type == ErosAccessory）= 1
//   - 其余道具（材料、货币等）= 10,000,000
func gmMaxCount(kind, itemType string) int64 {
	if !strings.EqualFold(kind, "item") || strings.EqualFold(itemType, "ErosAccessory") {
		return 1
	}
	return gmMaterialMaxCount
}

func (s *Server) gmGive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID    string `json:"id"`
		Type  string `json:"type"`
		Count int64  `json:"count"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if strings.TrimSpace(req.ID) == "" || req.Count == 0 {
		writeErr(w, errors.New("id and count required"))
		return
	}
	if req.Count < 0 {
		writeErr(w, errors.New("count must be positive"))
		return
	}
	s.mu.Lock()
	row, found := lookupGMItem(s.items, req.ID)
	if found {
		req.ID = row.ID
	}
	if req.Type == "" && found {
		req.Type = row.Type
	}
	if found && req.Count > gmMaxCount(row.Kind, row.Type) {
		max := gmMaxCount(row.Kind, row.Type)
		s.mu.Unlock()
		writeErr(w, fmt.Errorf("count exceeds GM limit: %s max %d", row.ID, max))
		return
	}
	if !found && req.Count > gmMaterialMaxCount {
		s.mu.Unlock()
		writeErr(w, fmt.Errorf("count exceeds GM limit: max %d", gmMaterialMaxCount))
		return
	}
	if found && req.Count > 0 {
		if kind := gmInstanceKind(row.Kind); kind != "" {
			tx, err := newItemGrant(s, s.loginBody, uint64(time.Now().Unix()))
			if err == nil {
				err = tx.grant(shopItem{ID: row.ID, Kind: kind, Count: uint64(req.Count)})
			}
			if err == nil {
				_, _, err = tx.commit(s.rev)
			}
			if err != nil {
				s.mu.Unlock()
				writeErr(w, err)
				return
			}
			s.log.Info("gm give instance", "id", row.ID, "kind", kind, "count", req.Count)
			s.mu.Unlock()
			writeJSONObj(w, map[string]any{"ok": true, "id": row.ID, "kind": kind, "count": req.Count})
			return
		}
	}
	newLogin, item, err := GiveItem(s.loginBody, req.ID, req.Type, req.Count)
	if err == nil {
		// 任何物品变动都可能影响某张池子的 #9（保底货币）/ #11（抽卡货币）余额，以及各 unit 的 #4 Affordable。
		if newLogin, err = syncAllPoolBalances(newLogin); err == nil {
			newLogin, err = s.refreshGachaAffordable(newLogin)
		}
		if err == nil {
			if synced, changed, eerr := s.syncErosUnlocks(newLogin); eerr == nil && changed {
				newLogin = synced
			}
		}
	}
	if err != nil {
		s.mu.Unlock()
		writeErr(w, err)
		return
	}
	err = s.writeLoginStateLocked(newLogin)
	s.mu.Unlock()
	if err != nil {
		writeErr(w, err)
		return
	}
	s.log.Info("gm give", "id", req.ID, "delta", req.Count, "count", item.Count)
	writeJSONObj(w, map[string]any{"ok": true, "item": item})
}

func (s *Server) gmMails(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	login := s.loginBody
	s.mu.Unlock()
	mails, err := Mails(login)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSONObj(w, map[string]any{"mails": mails})
}

func (s *Server) gmAddMail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Title      string     `json:"title"`
		Body       string     `json:"body"`
		ExpireDays int        `json:"expire_days"`
		Items      []MailItem `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, err)
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		req.Title = "GM 邮件"
	}
	s.mu.Lock()
	rows := s.items
	s.mu.Unlock()
	for i := range req.Items {
		if req.Items[i].ID == "" {
			writeErr(w, errors.New("mail attachment id required"))
			return
		}
		row, known := lookupGMItem(rows, req.Items[i].ID)
		if !known {
			writeErr(w, fmt.Errorf("mail attachment item %q not found in item table", req.Items[i].ID))
			return
		}
		req.Items[i].ID = row.ID
		if kind := gmInstanceKind(row.Kind); kind != "" {
			// 神器/战装/装备走模块 5/7/8 实例发放，附件 Type 必须用游戏内 kind。
			req.Items[i].Type = kind
		} else if req.Items[i].Type == "" {
			req.Items[i].Type = row.Type
		}
		if req.Items[i].Count == 0 {
			req.Items[i].Count = 1
		}
		if max := gmMaxCount(row.Kind, row.Type); req.Items[i].Count > uint64(max) {
			writeErr(w, fmt.Errorf("mail attachment count exceeds GM limit: %s max %d", req.Items[i].ID, max))
			return
		}
	}
	s.mu.Lock()
	newLogin, m, err := addMail(s.loginBody, s.offlineMailTemplate, req.Title, req.Body, req.Items, req.ExpireDays)
	if err != nil {
		s.mu.Unlock()
		writeErr(w, err)
		return
	}
	err = s.writeLoginStateLocked(newLogin)
	s.mu.Unlock()
	if err != nil {
		writeErr(w, err)
		return
	}
	s.log.Info("gm mail", "id", m.ID, "title", m.Title, "items", len(m.Items))
	writeJSONObj(w, map[string]any{"ok": true, "mail": m})
}

func (s *Server) gmStorage(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	state := s.storageState
	s.mu.Unlock()
	vals, keys, err := decodeStorageEntries(state)
	if err != nil {
		writeErr(w, err)
		return
	}
	entries := make([]map[string]string, 0, len(keys))
	for _, k := range keys {
		v := vals[k]
		entries = append(entries, map[string]string{
			"key":   k,
			"value": strings.ToValidUTF8(string(v), "?"),
		})
	}
	writeJSONObj(w, map[string]any{"entries": entries})
}

// writeLoginStateLocked replaces the snapshot only after it has been written successfully.
func (s *Server) writeLoginStateLocked(b []byte) error {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.stateDir, ".login-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(s.stateDir, "login.proto")); err != nil {
		return err
	}
	s.loginBody = b
	return nil
}

func writeJSONObj(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	w.WriteHeader(http.StatusBadRequest)
	writeJSONObj(w, map[string]any{"ok": false, "error": err.Error()})
}

func containsFold(s, q string) bool {
	return strings.Contains(strings.ToLower(s), q)
}

// gmGachaModes 返回当前模式表 + 每个池子的 SSR 候选（GM 面板下拉用）。
func (s *Server) gmGachaModes(w http.ResponseWriter, r *http.Request) {
	type modeRow struct {
		Pool   string `json:"pool"`
		Mode   string `json:"mode"`
		Target string `json:"target,omitempty"`
		Mult   uint64 `json:"mult"`
	}
	type poolRow struct {
		ID  string   `json:"id"`
		SSR []string `json:"ssr"`
	}
	s.mu.Lock()
	rows := make([]modeRow, 0, len(s.gachaModes))
	for k, v := range s.gachaModes {
		rows = append(rows, modeRow{Pool: k, Mode: v.Mode, Target: v.Target, Mult: v.Mult})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Pool < rows[j].Pool })
	pools := []poolRow{}
	if parsed, err := parseGachaPools(s.loginBody); err == nil {
		ids := make([]string, 0, len(parsed))
		for id := range parsed {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			seen := map[string]bool{}
			ssr := []string{}
			for _, reward := range parsed[id].effectiveRewards() {
				if s.rewardLevel(reward.id, reward.kind) == 2 && !seen[reward.id] {
					seen[reward.id] = true
					ssr = append(ssr, reward.id)
				}
			}
			sort.Strings(ssr)
			pools = append(pools, poolRow{ID: id, SSR: ssr})
		}
	}
	s.mu.Unlock()
	writeJSONObj(w, map[string]any{"ok": true, "modes": rows, "pools": pools})
}

// gmSetGachaMode 切换池内抽卡模式：pool 留空或 "*" 表示所有池子的默认模式。
func (s *Server) gmSetGachaMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Pool   string `json:"pool"`
		Mode   string `json:"mode"`
		Target string `json:"target"`
		Mult   uint64 `json:"mult"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, err)
		return
	}
	pool := strings.TrimSpace(req.Pool)
	if pool == "" {
		pool = "*"
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	target := strings.TrimSpace(req.Target)
	switch mode {
	case "", "default":
		mode = "default"
	case "random_ssr":
		target = ""
	case "pick_ssr":
		if target == "" {
			writeErr(w, errors.New("pick_ssr requires target (SSR item id)"))
			return
		}
	default:
		writeErr(w, errors.New("mode must be default / random_ssr / pick_ssr"))
		return
	}
	if req.Mult != 0 && req.Mult != 1 && req.Mult != 10 {
		writeErr(w, errors.New("mult must be 0 (all) / 1 / 10"))
		return
	}
	s.mu.Lock()
	if s.gachaModes == nil {
		s.gachaModes = map[string]gachaMode{}
	}
	if mode == "default" {
		delete(s.gachaModes, pool)
	} else {
		s.gachaModes[pool] = gachaMode{Mode: mode, Target: target, Mult: req.Mult}
	}
	err := s.saveGachaModesLocked()
	s.mu.Unlock()
	if err != nil {
		writeErr(w, err)
		return
	}
	s.log.Info("gm gacha mode set", "pool", pool, "mode", mode, "target", target, "mult", req.Mult)
	writeJSONObj(w, map[string]any{"ok": true, "pool": pool, "mode": mode, "target": target, "mult": req.Mult})
}

const gmPage = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<title>Rise of Eros 离线服 GM</title>
<style>
  :root{--bg:#f7efe2;--panel:#fffaf1;--line:#ead9bd;--ink:#3d2e22;--muted:#9a866b;--accent:#c05621;--accent2:#e08a3c;--chip:#f3e4cc;--chipon:#fbd7ad}
  *{box-sizing:border-box}
  body{margin:0;font-family:system-ui,"Microsoft YaHei",sans-serif;background:radial-gradient(1200px 600px at 10% -10%,#fdf3df,#f6ecdc 60%,#f2e4cf);color:var(--ink);min-height:100vh}
  header{display:flex;align-items:center;gap:14px;padding:13px 22px;background:linear-gradient(90deg,#f9e6c8,#fdf5e6);border-bottom:1px solid var(--line);position:sticky;top:0;z-index:5}
  header h1{font-size:17px;margin:0;letter-spacing:.5px;color:#6b3410}
  header .pill{margin-left:auto;font-size:12px;color:var(--muted)}
  .gmnote{padding:8px 22px;font-size:12.5px;color:#8a4b1f;background:#fbebd3;border-bottom:1px solid var(--line)}
  nav{display:flex;flex-wrap:wrap;gap:8px;padding:12px 22px 0}
  nav button{background:#fdf6ea;border:1px solid var(--line);color:var(--ink);border-radius:999px;padding:7px 16px;font-size:13px;cursor:pointer}
  nav button:hover{border-color:var(--accent2)}
  nav button.on{background:var(--accent);border-color:var(--accent);color:#fff8ef;box-shadow:0 4px 12px rgba(192,86,33,.25)}
  main{padding:16px 22px 50px;max-width:1340px}
  .panel{display:none}
  .panel.on{display:block}
  section{background:var(--panel);border:1px solid var(--line);border-radius:14px;padding:14px 16px;box-shadow:0 2px 10px rgba(120,80,40,.06)}
  section+section{margin-top:14px}
  h2{font-size:14px;margin:0 0 10px;color:#8a4b1f}
  .row{display:flex;gap:8px;align-items:center;flex-wrap:wrap}
  input,select,textarea,button{font-family:inherit;font-size:13px;color:var(--ink);background:#fffdf8;border:1px solid var(--line);border-radius:8px;padding:6px 9px}
  input:focus,select:focus,textarea:focus{outline:2px solid #f0c88f;border-color:var(--accent2)}
  button{cursor:pointer}
  button.primary{background:var(--accent);border-color:var(--accent);color:#fff8ef}
  button.primary:hover{background:#a84a1c}
  button.ghost{background:#fdf6ea}
  button.ghost:hover{border-color:var(--accent2)}
  .chips{display:flex;flex-wrap:wrap;gap:6px;margin:10px 0}
  .chip{background:var(--chip);border:1px solid var(--line);border-radius:999px;padding:4px 12px;font-size:12px;cursor:pointer;user-select:none}
  .chip:hover{border-color:var(--accent2)}
  .chip.on{background:var(--chipon);border-color:var(--accent2);color:#7a3c12;font-weight:600}
  .wrap{max-height:62vh;overflow:auto;border:1px solid var(--line);border-radius:10px;background:#fffdf8}
  table{border-collapse:separate;border-spacing:0;width:100%;font-size:12.5px}
  th{position:sticky;top:0;background:#f9edd8;text-align:left;padding:8px 9px;color:#7a3c12;border-bottom:1px solid var(--line);z-index:1;font-weight:600}
  td{padding:6px 9px;border-bottom:1px solid #f1e4cd;vertical-align:middle}
  tr:hover td{background:#fff6e8}
  td.mono{font-family:Consolas,monospace;font-size:11.5px;color:#6b5540}
  .muted{color:var(--muted);font-size:12px}
  .grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(230px,1fr));gap:8px}
  .card{background:#fffdf8;border:1px solid var(--line);border-radius:10px;padding:10px 12px}
  .card b{font-size:13px;word-break:break-all}
  .card .sub{color:var(--muted);font-size:12px;margin-top:4px}
  pre{margin:0;white-space:pre-wrap;word-break:break-all;font-size:12px;max-height:60vh;overflow:auto;background:#fffdf8;border:1px solid var(--line);border-radius:8px;padding:10px;line-height:1.5}
  .att{display:inline-block;background:var(--chip);border:1px solid var(--line);border-radius:999px;padding:2px 10px;font-size:12px;margin-right:6px}
  .toast{position:fixed;right:22px;bottom:22px;background:#3d2e22;color:#fff6e6;padding:10px 16px;border-radius:10px;font-size:13px;opacity:0;transition:.2s;pointer-events:none;z-index:9}
  .toast.on{opacity:1}
  #pager{display:grid;grid-template-columns:repeat(11,46px);grid-auto-rows:30px;column-gap:6px;row-gap:6px;justify-content:start;align-items:center;min-height:30px}
  .pg{width:46px;min-width:46px;height:30px;padding:0 4px;text-align:center;font-variant-numeric:tabular-nums;background:#fdf6ea;border:1px solid var(--line);border-radius:8px;font-size:13px}
  .pg:hover:not(:disabled){border-color:var(--accent2)}
  .pg.on{background:var(--accent);border-color:var(--accent);color:#fff8ef}
  .pg:disabled{opacity:.35;cursor:default}
  .pg.blank{visibility:hidden}
</style>
</head>
<body>
<header><h1>Rise of Eros · 离线服 GM</h1><span class="pill" id="headstat"></span></header>
<div class="gmnote">目前GM仍未完善,推荐大家只发一些简单的SSR箱子和货币.物品库发放需要重启游戏才能看到存档变化,邮件是实时的</div>
<nav>
  <button class="on" data-tab="items" onclick="tab('items',this)">物品库 · 发放</button>
  <button data-tab="inv" onclick="tab('inv',this)">背包</button>
  <button data-tab="mail" onclick="tab('mail',this)">发邮件</button>
  <button data-tab="mails" onclick="tab('mails',this)">邮箱</button>
  <button data-tab="storage" onclick="tab('storage',this)">存档</button>
  <button data-tab="gacha" onclick="tab('gacha',this)">卡池模式</button>
</nav>
<main>
  <div class="panel on" id="p-items">
    <section>
      <h2>搜索物品</h2>
      <div class="row">
        <input id="q" placeholder="搜 id / 名称 / type…（回车搜索）" style="width:340px" onkeydown="if(event.key==='Enter')search()">
        <button class="primary" onclick="search()">搜索</button>
        <span id="cnt" class="muted"></span>
      </div>
      <div class="chips" id="kinds"></div>
      <div class="wrap"><table id="items"><thead><tr><th>id</th><th>类型</th><th>type</th><th>稀有</th><th>名称</th><th style="width:82px">数量</th><th style="width:70px"></th></tr></thead><tbody></tbody></table></div>
      <div id="pager" style="margin-top:10px"></div>
    </section>
    <section>
      <h2>直接发放（表里没有的 id 也能填）</h2>
      <div class="row">
        <input id="gid" placeholder="物品 id 或名称" style="width:260px">
        <input id="gtype" placeholder="type（可留空按表推断）" style="width:220px">
        <input id="gcnt" type="number" value="1" min="1" style="width:82px">
        <button class="primary" onclick="giveRaw()">发放</button>
      </div>
    </section>
  </div>

  <div class="panel" id="p-inv">
    <section>
      <h2>当前背包（/login 快照）</h2>
      <div class="row" style="margin-bottom:10px"><button class="ghost" onclick="loadInv()">刷新</button><span id="invsum" class="muted"></span></div>
      <div class="grid" id="inv"></div>
    </section>
  </div>

  <div class="panel" id="p-mail">
    <section>
      <h2>写一封邮件</h2>
      <div class="row" style="margin-bottom:8px"><input id="mtitle" placeholder="标题" style="flex:1"></div>
      <div class="row" style="margin-bottom:8px"><textarea id="mbody" rows="4" placeholder="正文" style="flex:1"></textarea></div>
      <div class="row" style="margin-bottom:8px"><input id="mexp" type="number" value="30" style="width:86px"><span class="muted">过期天数</span></div>
      <div class="row" style="margin-bottom:8px"><span class="muted">附件：</span><span id="mattach"></span></div>
      <div class="row" style="margin-bottom:10px">
        <input id="aitem" placeholder="附件物品 id 或名称" style="width:240px">
        <input id="acnt" type="number" value="1" min="1" style="width:82px">
        <button class="ghost" onclick="addAttach()">添加附件</button>
      </div>
      <button class="primary" onclick="sendMail()">发送邮件</button>
    </section>
  </div>

  <div class="panel" id="p-mails">
    <section>
      <h2>邮箱列表</h2>
      <div class="row" style="margin-bottom:10px"><button class="ghost" onclick="loadMails()">刷新</button></div>
      <div id="mails" class="muted">加载中…</div>
    </section>
  </div>

  <div class="panel" id="p-storage">
    <section>
      <h2>存档 storage</h2>
      <div class="row" style="margin-bottom:10px"><button class="ghost" onclick="loadStorage()">刷新</button></div>
      <pre id="storage"></pre>
    </section>
  </div>

  <div class="panel" id="p-gacha">
    <section>
      <h2>卡池抽卡模式（GM 覆盖，抽卡时生效）</h2>
      <div class="row" style="margin-bottom:8px">
        <select id="gmPool" onchange="paintSSR()"></select>
        <select id="gmMode">
          <option value="default">默认概率</option>
          <option value="random_ssr">全随机 SSR</option>
          <option value="pick_ssr">全指定 SSR</option>
        </select>
        <select id="gmMult">
          <option value="0">单抽+十连</option>
          <option value="1">仅单抽</option>
          <option value="10">仅十连</option>
        </select>
        <input id="gmTarget" placeholder="指定 SSR id（逗号分隔多个）" style="width:300px" list="gmSSRList">
        <datalist id="gmSSRList"></datalist>
        <button class="primary" onclick="setGachaMode()">应用</button>
      </div>
      <div class="muted" id="gmHint">池选「* 所有池子」= 全局默认模式；单池条目优先。模式在下一次 /gacha/play 生效。</div>
      <div class="wrap" style="margin-top:10px"><table id="gmModes"><thead><tr><th>池</th><th>模式</th><th>抽数范围</th><th>指定 SSR</th><th style="width:70px"></th></tr></thead><tbody></tbody></table></div>
    </section>
  </div>
</main>
<div class="toast" id="toast"></div>
<script>
var all=[],page=1,curKind='',attach=[];
var KIND_ZH={item:'道具',equip:'装备',suit:'服装',artifact:'神器',character:'角色'};
var PAGE=20;
function esc(s){return String(s==null?"":s).replace(/[&<>"]/g,function(c){return {"&":"&amp;","<":"&lt;",">":"&gt;","\"":"&quot;"}[c]})}
function toast(msg){var t=document.getElementById('toast');t.textContent=msg;t.classList.add('on');clearTimeout(window.__tt);window.__tt=setTimeout(function(){t.classList.remove('on')},2400)}
function tab(name,btn){
  document.querySelectorAll('nav button').forEach(function(b){b.classList.toggle('on',b===btn)});
  document.querySelectorAll('.panel').forEach(function(p){p.classList.toggle('on',p.id==='p-'+name)});
  if(name==='inv')loadInv();
  if(name==='mails')loadMails();
  if(name==='storage')loadStorage();
  if(name==='gacha')loadGachaModes();
}
async function loadKinds(){
  var r=await fetch('/api/kinds'); var j=await r.json();
  var box=document.getElementById('kinds'); box.innerHTML='';
  var allBtn=document.createElement('span'); allBtn.className='chip on'; allBtn.textContent='全部（'+(j.table_size||0)+'）';
  allBtn.onclick=function(){curKind='';paintChips();search()}; box.appendChild(allBtn);
  for(var i=0;i<(j.kinds||[]).length;i++){
    var k=j.kinds[i];
    var c=document.createElement('span'); c.className='chip'; c.dataset.kind=k.kind;
    c.textContent=(KIND_ZH[k.kind]||k.kind)+'（'+k.count+'）';
    c.onclick=function(){curKind=this.dataset.kind;paintChips();search()};
    box.appendChild(c);
  }
  document.getElementById('headstat').textContent='物品表 '+j.table_size+' 条 · '+(j.kinds||[]).length+' 个分类';
}
function paintChips(){
  document.querySelectorAll('#kinds .chip').forEach(function(c){c.classList.toggle('on',(c.dataset.kind||'')===curKind)});
}
// 7 个数字槽固定不变：少于 7 页时多余槽位留空隐藏；超过 7 页时以当前页为中心
// 显示连续 7 页，始终渲染 11 个固定尺寸按钮（首页/上一页/7 数字/下一页/末页），
// 页码变化不会改变按钮数量、宽度或位置。
function pagerWindow(cur,n){
  var count=Math.min(n,7), start=1;
  if(n>7) start=Math.min(Math.max(1,cur-3),n-6);
  var out=[];
  for(var i=0;i<7;i++) out.push(i<count?start+i:0);
  return out;
}
function paintPager(n){
  var box=document.getElementById('pager');
  if(box.children.length!==11){
    box.innerHTML='';
    for(var i=0;i<11;i++){
      var b=document.createElement('button'); b.className='pg'; b.type='button';
      box.appendChild(b);
    }
  }
  var bs=box.children;
  function set(i,txt,p,dis,on,blank){
    var b=bs[i];
    b.className='pg'+(on?' on':'')+(blank?' blank':'');
    b.textContent=txt; b.disabled=dis||blank;
    b.onclick=(dis||blank)?null:function(){goPage(p)};
  }
  set(0,'«',1,page<=1,false,false);
  set(1,'‹',page-1,page<=1,false,false);
  var win=pagerWindow(page,n);
  for(var i=0;i<7;i++){
    if(!win[i]) set(2+i,'',0,true,false,true);
    else set(2+i,String(win[i]),win[i],false,win[i]===page,false);
  }
  set(9,'›',page+1,page>=n,false,false);
  set(10,'»',n,page>=n,false,false);
}
function goPage(p){
  var n=Math.max(1,Math.ceil(all.length/PAGE));
  page=Math.min(n,Math.max(1,p)); render();
  var w=document.querySelector('#p-items .wrap'); if(w)w.scrollTop=0;
}
function render(){
  var tb=document.querySelector('#items tbody'); tb.innerHTML='';
  var pages=Math.max(1,Math.ceil(all.length/PAGE));
  if(page>pages)page=pages;
  var from=(page-1)*PAGE, slice=all.slice(from,from+PAGE);
  for(var i=0;i<slice.length;i++){
    var it=slice[i];
    var tr=document.createElement('tr');
    tr.innerHTML='<td class="mono">'+esc(it.id)+'</td><td>'+esc(KIND_ZH[it.kind]||it.kind)+'</td><td>'+esc(it.type)+'</td><td>'+esc(it.rarity)+'</td><td>'+esc(it.name_zh||it.name_tw||it.name_en||'')+'</td><td><input type="number" value="1" min="1" style="width:70px"></td><td></td>';
    var btn=document.createElement('button'); btn.className='primary'; btn.textContent='给予';
    (function(row,item){btn.onclick=function(){give(item.id,item.type,row.querySelector('input').value)}})(tr,it);
    tr.lastChild.appendChild(btn);
    tb.appendChild(tr);
  }
  paintPager(pages);
  document.getElementById('cnt').textContent='匹配 '+all.length+' 条 · 第 '+page+' / '+pages+' 页';
}
async function search(){
  var q=document.getElementById('q').value.trim();
  document.getElementById('cnt').textContent='加载中…';
  var r=await fetch('/api/items?q='+encodeURIComponent(q)+'&kind='+encodeURIComponent(curKind)+'&limit=5000');
  var j=await r.json();
  all=j.items||[]; page=1; render();
}
async function give(id,type,cnt){
  var r=await fetch('/api/give',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id:id,type:type,count:parseInt(cnt||'1')})});
  var j=await r.json();
  if(j.ok){toast('已发放 '+id+' → 总数 '+j.item.count);loadInv()}else{toast('失败: '+j.error)}
}
async function giveRaw(){
  var id=document.getElementById('gid').value.trim();
  var type=document.getElementById('gtype').value.trim();
  var cnt=parseInt(document.getElementById('gcnt').value||'1');
  if(!id){toast('请先填物品 id');return}
  var r=await fetch('/api/give',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id:id,type:type,count:cnt})});
  var j=await r.json();
  if(j.ok){toast('已发放 '+id+' → 总数 '+j.item.count);loadInv()}else{toast('失败: '+j.error)}
}
function addAttach(){
  var id=document.getElementById('aitem').value.trim(); var c=parseInt(document.getElementById('acnt').value||'1');
  if(!id)return; attach.push({id:id,count:c}); document.getElementById('aitem').value=''; renderAttach();
}
function renderAttach(){
  var box=document.getElementById('mattach');
  if(!attach.length){box.innerHTML='<span class="muted">（无）</span>';return}
  box.innerHTML=attach.map(function(a){return '<span class="att">'+esc(a.id)+' × '+a.count+'</span>'}).join('');
}
async function sendMail(){
  // 输入框里还留着物品 id 时，发送前自动加入附件，避免只填不点“添加附件”而发出空邮件。
  var pending=document.getElementById('aitem').value.trim();
  if(pending){ addAttach(); }
  var r=await fetch('/api/mail',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({title:document.getElementById('mtitle').value,body:document.getElementById('mbody').value,expire_days:parseInt(document.getElementById('mexp').value),items:attach})});
  var j=await r.json();
  if(j.ok){toast('已发送，邮件 id '+j.mail.id);attach=[];renderAttach();loadMails()}else{toast('失败: '+j.error)}
}
async function loadInv(){
  var r=await fetch('/api/inventory'); var j=await r.json();
  var items=j.items||[];
  document.getElementById('invsum').textContent=items.length+' 种物品';
  var box=document.getElementById('inv'); box.innerHTML='';
  if(!items.length){box.innerHTML='<div class="muted">背包为空</div>';return}
  items.slice().sort(function(a,b){return (b.count||0)-(a.count||0)}).forEach(function(i){
    var d=document.createElement('div'); d.className='card';
    d.innerHTML='<b>'+esc(i.id)+'</b><div class="sub">type '+esc(i.type)+' × '+esc(i.count)+'</div>';
    box.appendChild(d);
  });
}
async function loadMails(){
  var r=await fetch('/api/mails'); var j=await r.json();
  var box=document.getElementById('mails'); box.innerHTML='';
  var ms=(j.mails||[]).slice(0,30);
  if(!ms.length){box.innerHTML='<div class="muted">邮箱为空</div>';return}
  ms.forEach(function(m){
    var d=document.createElement('div'); d.className='card'; d.style.marginBottom='8px';
    var at=(m.items||[]).map(function(i){return '<span class="att">'+esc(i.id)+' × '+i.count+'</span>'}).join('');
    d.innerHTML='<b>'+esc(m.title)+'</b> <span class="muted">'+esc(m.id)+'</span><div class="sub">'+(at||'<span class="muted">无附件</span>')+'</div>';
    box.appendChild(d);
  });
}
async function loadStorage(){
  var r=await fetch('/api/storage'); var j=await r.json();
  document.getElementById('storage').textContent=(j.entries||[]).map(function(e){return e.key+' = '+e.value}).join('\n');
}
renderAttach(); loadKinds().then(function(){search()}); loadInv();

var gmPools=[];
function gachaModeLabel(m){return m==='random_ssr'?'全随机 SSR':(m==='pick_ssr'?'全指定 SSR':'默认概率')}
function gachaMultLabel(m){return m==='10'?'仅十连':(m==='1'?'仅单抽':'单抽+十连')}
function paintSSR(){
  var sel=document.getElementById('gmPool'); var p=sel?sel.value:'';
  var ssr=[]; gmPools.forEach(function(x){if(x.id===p)ssr=x.ssr||[]});
  document.getElementById('gmSSRList').innerHTML=ssr.map(function(id){return '<option value="'+esc(id)+'"></option>'}).join('');
}
async function loadGachaModes(){
  var r=await fetch('/api/gacha/modes'); var j=await r.json();
  gmPools=j.pools||[]; var modes=j.modes||[];
  var sel=document.getElementById('gmPool'); var cur=sel.value;
  sel.innerHTML='<option value="*">* 所有池子</option>'+gmPools.map(function(p){return '<option value="'+esc(p.id)+'">'+esc(p.id)+'（SSR '+(p.ssr||[]).length+'）</option>'}).join('');
  if(cur)sel.value=cur;
  paintSSR();
  var tb=document.querySelector('#gmModes tbody'); tb.innerHTML='';
  if(!modes.length){tb.innerHTML='<tr><td colspan="5" class="muted">全部卡池使用默认概率</td></tr>';return}
  modes.forEach(function(m){
    var tr=document.createElement('tr');
    tr.innerHTML='<td class="mono">'+esc(m.pool)+'</td><td>'+esc(gachaModeLabel(m.mode))+'</td><td>'+esc(gachaMultLabel(String(m.mult||0)))+'</td><td class="mono">'+esc(m.target||'-')+'</td><td></td>';
    var b=document.createElement('button'); b.className='ghost'; b.textContent='清除';
    (function(pool){b.onclick=function(){delGachaMode(pool)}})(m.pool);
    tr.lastChild.appendChild(b); tb.appendChild(tr);
  });
}
async function setGachaMode(){
  var pool=document.getElementById('gmPool').value;
  var mode=document.getElementById('gmMode').value;
  var mult=parseInt(document.getElementById('gmMult').value||'0');
  var target=document.getElementById('gmTarget').value.trim();
  if(mode==='pick_ssr'&&!target){toast('请填指定 SSR id');return}
  var r=await fetch('/api/gacha/mode',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({pool:pool,mode:mode,target:target,mult:mult})});
  var j=await r.json();
  if(j.ok){toast('已设置：'+pool+' → '+gachaModeLabel(mode)+' '+gachaMultLabel(String(mult)));loadGachaModes()}else{toast('失败: '+j.error)}
}
async function delGachaMode(pool){
  var r=await fetch('/api/gacha/mode',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({pool:pool,mode:'default'})});
  var j=await r.json();
  if(j.ok){toast('已清除 '+pool);loadGachaModes()}else{toast('失败: '+j.error)}
}
</script>
</body>
</html>
`

func (s *Server) gmOfflineAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.mu.Lock()
		account, ok := s.offlineAccountSnapshotLocked()
		accounts := s.offlineAccountListLocked()
		s.mu.Unlock()
		writeJSONObj(w, map[string]any{"ok": true, "guest": !ok, "account": publicOfflineAccount(account, ok), "accounts": accounts, "fresh_registration": len(s.offlineStarterLogin) > 0})
		return
	}
	w.Header().Set("Allow", "GET")
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *Server) gmOfflineAccountRegister(w http.ResponseWriter, r *http.Request) {
	s.gmOfflineAccountAction(w, r, "register")
}

func (s *Server) gmOfflineAccountLogin(w http.ResponseWriter, r *http.Request) {
	s.gmOfflineAccountAction(w, r, "login")
}

func (s *Server) gmOfflineAccountNickname(w http.ResponseWriter, r *http.Request) {
	s.gmOfflineAccountAction(w, r, "nickname")
}

func (s *Server) gmOfflineAccountDelete(w http.ResponseWriter, r *http.Request) {
	s.gmOfflineAccountAction(w, r, "delete")
}

func (s *Server) gmOfflineAccountAction(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Nickname string `json:"nickname"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeErr(w, fmt.Errorf("offline account: invalid request: %w", err))
		return
	}
	account, err := s.runOfflineAccountAction(action, req)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errOfflineAccountExists) {
			status = http.StatusConflict
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.mu.Lock()
	guest := s.offlineAccount == nil
	s.mu.Unlock()
	writeJSONObj(w, map[string]any{"ok": true, "guest": guest, "account": account})
}

func (s *Server) runOfflineAccountAction(action string, req struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Nickname string `json:"nickname"`
}) (offlineAccountState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var account offlineAccountState
	var err error
	switch action {
	case "register":
		account, err = s.registerOfflineAccountLocked(req.Username, req.Password, req.Nickname)
	case "login":
		account, err = s.loginOfflineAccountLocked(req.Username, req.Password)
	case "nickname":
		account, err = s.updateOfflineNicknameLocked(req.Username, req.Password, req.Nickname)
	case "delete":
		account, err = s.deleteOfflineAccountLocked(req.Username, req.Password)
	default:
		err = errors.New("unknown offline account action")
	}
	if err != nil {
		return offlineAccountState{}, err
	}
	if s.log != nil {
		s.log.Info("offline account action", "action", action, "username", account.Username, "user_facing_id", account.UserFacingID)
	}
	account.PasswordSalt = ""
	account.PasswordHash = ""
	return account, nil
}
