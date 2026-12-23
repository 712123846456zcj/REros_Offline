package offline

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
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
	mux.HandleFunc("/api/inventory", s.gmInventory)
	mux.HandleFunc("/api/give", s.gmGive)
	mux.HandleFunc("/api/mails", s.gmMails)
	mux.HandleFunc("/api/mail", s.gmAddMail)
	mux.HandleFunc("/api/storage", s.gmStorage)
	return mux
}

func (s *Server) gmItems(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	kind := r.URL.Query().Get("kind")
	typ := r.URL.Query().Get("type")
	limit := 200
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 2000 {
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
	if req.ID == "" || req.Count == 0 {
		writeErr(w, errors.New("id and count required"))
		return
	}
	if req.Type == "" {
		s.mu.Lock()
		for _, it := range s.items {
			if it.ID == req.ID {
				req.Type = it.Type
				break
			}
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	newLogin, item, err := GiveItem(s.loginBody, req.ID, req.Type, req.Count)
	if err != nil {
		s.mu.Unlock()
		writeErr(w, err)
		return
	}
	s.loginBody = newLogin
	cur := s.loginBody
	s.mu.Unlock()
	s.saveLoginState(cur)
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
	for i := range req.Items {
		if req.Items[i].Type == "" {
			s.mu.Lock()
			for _, it := range s.items {
				if it.ID == req.Items[i].ID {
					req.Items[i].Type = it.Type
					break
				}
			}
			s.mu.Unlock()
		}
		if req.Items[i].Count == 0 {
			req.Items[i].Count = 1
		}
	}
	s.mu.Lock()
	newLogin, m, err := AddMail(s.loginBody, req.Title, req.Body, req.Items, req.ExpireDays)
	if err != nil {
		s.mu.Unlock()
		writeErr(w, err)
		return
	}
	s.loginBody = newLogin
	cur := s.loginBody
	s.mu.Unlock()
	s.saveLoginState(cur)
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

func (s *Server) saveLoginState(b []byte) {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		s.log.Warn("save login state mkdir failed", "err", err)
		return
	}
	if err := os.WriteFile(s.stateDir+"/login.proto", b, 0o644); err != nil {
		s.log.Warn("save login state failed", "err", err)
	}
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

const gmPage = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<title>Rise of Eros 离线服 GM</title>
<style>
  body{font-family:system-ui,"Microsoft YaHei",sans-serif;margin:0;background:#14161c;color:#e6e6e6}
  header{padding:12px 18px;background:#1e2230;border-bottom:1px solid #2c3244}
  h1{font-size:16px;margin:0}
  main{display:grid;grid-template-columns:1fr 420px;gap:14px;padding:14px}
  section{background:#1b1f2a;border:1px solid #2c3244;border-radius:8px;padding:12px}
  h2{font-size:14px;margin:0 0 8px}
  input,select,textarea,button{background:#232838;color:#e6e6e6;border:1px solid #39405a;border-radius:4px;padding:5px 7px;font-size:13px}
  button{cursor:pointer;background:#2d4a7a}
  button:hover{background:#3a5f9c}
  table{border-collapse:collapse;width:100%;font-size:12px}
  td,th{border-bottom:1px solid #2c3244;padding:3px 5px;text-align:left}
  .muted{color:#8892a6}
  .row{display:flex;gap:6px;align-items:center;margin-bottom:6px;flex-wrap:wrap}
  #items td.id{font-family:Consolas,monospace;font-size:11px}
  pre{white-space:pre-wrap;word-break:break-all;font-size:12px;max-height:220px;overflow:auto}
</style>
</head>
<body>
<header><h1>Rise of Eros 离线服 GM 工具</h1></header>
<main>
<div>
  <section>
    <h2>物品表 / 发放物品</h2>
    <div class="row">
      <input id="q" placeholder="搜 id 或名称（如 金币 / gem / ticket）" style="width:260px">
      <select id="kind"><option value="">全部 kind</option><option>item</option><option>suit</option><option>equip</option><option>artifact</option><option>character</option></select>
      <button onclick="search(1)">搜索</button>
      <span id="cnt" class="muted"></span>
    </div>
    <table id="items"><thead><tr><th>id</th><th>kind</th><th>type</th><th>稀有</th><th>名称(简)</th><th>数量</th><th></th></tr></thead><tbody></tbody></table>
  </section>
  <section style="margin-top:12px">
    <h2>当前背包（/login 快照）</h2>
    <div id="inv" class="muted">加载中…</div>
  </section>
</div>
<div>
  <section>
    <h2>发邮件</h2>
    <div class="row"><input id="mtitle" placeholder="标题" style="flex:1"></div>
    <div class="row"><textarea id="mbody" rows="4" placeholder="正文" style="flex:1"></textarea></div>
    <div class="row"><input id="mexp" type="number" value="30" style="width:80px"> <span class="muted">过期天数</span></div>
    <div id="mattach"></div>
    <div class="row">
      <input id="aitem" placeholder="附件物品 id" style="width:200px">
      <input id="acnt" type="number" value="1" style="width:70px">
      <button onclick="addAttach()">添加附件</button>
    </div>
    <button onclick="sendMail()">发送邮件</button>
    <div id="mres" class="muted"></div>
  </section>
  <section style="margin-top:12px">
    <h2>邮箱列表</h2>
    <div id="mails" class="muted">加载中…</div>
  </section>
  <section style="margin-top:12px">
    <h2>存档 storage</h2>
    <pre id="storage"></pre>
  </section>
</div>
</main>
<script>
let attach = [];
function esc(s){return String(s==null?"":s).replace(/[&<>"]/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;","\"":"&quot;"}[c]))}
async function search(n){
  const q=document.getElementById("q").value, kind=document.getElementById("kind").value;
  const r=await fetch("/api/items?q="+encodeURIComponent(q)+"&kind="+encodeURIComponent(kind)+"&limit=300");
  const j=await r.json();
  document.getElementById("cnt").textContent="匹配 "+j.total+" / 表 "+j.table_size;
  const tb=document.querySelector("#items tbody"); tb.innerHTML="";
  for(const it of (j.items||[])){
    const tr=document.createElement("tr");
    tr.innerHTML="<td class=id>"+esc(it.id)+"</td><td>"+esc(it.kind)+"</td><td>"+esc(it.type)+"</td><td>"+esc(it.rarity)+"</td><td>"+esc(it.name_zh||it.name_en||it.name_tw)+"</td>"+
      "<td><input type=number value=1 style='width:70px' id='c_"+btoa(it.id).replace(/=/g,"")+"'></td>"+
      "<td><button onclick='give(\""+esc(it.id)+"\",\""+esc(it.type)+"\",this)'>给予</button></td>";
    tb.appendChild(tr);
  }
}
async function give(id,type,btn){
  const tr=btn.closest("tr"); const c=tr.querySelector("input").value;
  const r=await fetch("/api/give",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({id:id,type:type,count:parseInt(c)})});
  const j=await r.json(); alert(j.ok?("已发放 "+id+" → 总数 "+j.item.count):("失败: "+j.error)); if(j.ok) loadInv();
}
function addAttach(){
  const id=document.getElementById("aitem").value.trim(); const c=parseInt(document.getElementById("acnt").value||"1");
  if(!id) return; attach.push({id:id,count:c}); document.getElementById("aitem").value=""; renderAttach();
}
function renderAttach(){document.getElementById("mattach").textContent="附件: "+attach.map(a=>a.id+" x"+a.count).join(", ")}
async function sendMail(){
  const r=await fetch("/api/mail",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({title:document.getElementById("mtitle").value,body:document.getElementById("mbody").value,expire_days:parseInt(document.getElementById("mexp").value),items:attach})});
  const j=await r.json(); document.getElementById("mres").textContent=j.ok?("已发送，邮件 id "+j.mail.id):("失败: "+j.error);
  if(j.ok){attach=[];renderAttach();loadMails()}
}
async function loadInv(){
  const r=await fetch("/api/inventory"); const j=await r.json();
  document.getElementById("inv").innerHTML=(j.items||[]).map(i=>"<div>"+esc(i.id)+" <span class=muted>"+esc(i.type)+"</span> × "+i.count+"</div>").join("");
}
async function loadMails(){
  const r=await fetch("/api/mails"); const j=await r.json();
  document.getElementById("mails").innerHTML=(j.mails||[]).slice(0,20).map(m=>"<div><b>"+esc(m.title)+"</b> <span class=muted>"+esc(m.id)+"</span><br><span class=muted>"+esc((m.items||[]).map(i=>i.id+"×"+i.count).join(", "))+"</span></div>").join("");
}
async function loadStorage(){
  const r=await fetch("/api/storage"); const j=await r.json();
  document.getElementById("storage").textContent=(j.entries||[]).map(e=>e.key+" = "+e.value).join("\n");
}
search(1); loadInv(); loadMails(); loadStorage();
</script>
</body>
</html>
`
