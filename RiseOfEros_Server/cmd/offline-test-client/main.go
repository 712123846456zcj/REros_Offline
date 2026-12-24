package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sync"
	"time"
)

const page = `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>通常召唤·女神｜离线验收</title><style>
*{box-sizing:border-box}body{margin:0;background:#f4f1ed;color:#241d26;font:16px/1.55 system-ui,sans-serif}main{max-width:760px;margin:9vh auto;padding:0 22px}header small{color:#645869;letter-spacing:.14em}h1{font-size:clamp(29px,5vw,44px);margin:10px 0}.panel{background:#fff;border:1px solid #e3dce3;border-radius:16px;padding:22px;margin:17px 0}.stats{display:flex;flex-wrap:wrap;gap:25px}strong{display:block;font-size:1.6rem}button{background:#513364;color:#fff;border:0;border-radius:8px;padding:11px 18px;font:inherit;cursor:pointer}button.secondary{color:#513364;background:#ede5ef}button:disabled{opacity:.45;cursor:default}form{display:flex;gap:10px;flex-wrap:wrap}.muted{color:#645869}.warn{color:#852b22}.ok{color:#1e5c40}code{overflow-wrap:anywhere}
</style><main><header><small>Rise of Eros · 本地测试客户端</small><h1>通常召唤·女神</h1><p class="muted">{{.Endpoint}} · 不运行原版 Unity 动画和引导</p></header>
<section class="panel"><div class="stats"><div>常驻券<strong>{{if .Ready}}{{.State.Pool.Tickets}}{{else}}—{{end}}</strong></div><div>古神徽记<strong>{{if .Ready}}{{.State.Pool.Luck}}{{else}}—{{end}}</strong></div><div>主线 1-2<strong>{{if .Ready}}{{if .State.Cleared}}已通关 · {{.State.Stars}} 星{{else}}未通关{{end}}{{else}}—{{end}}</strong></div></div>
{{if .Mismatch}}<p class="warn">背包与池余额不同，暂不可抽卡。背包：券 {{.State.Inventory.Tickets}}，徽记 {{.State.Inventory.Luck}}。</p>{{end}}
<form method="post"><input type="hidden" name="token" value="{{.Token}}"><button type="submit" name="action" value="draw" {{if not .CanDraw}}disabled{{end}}>召唤 1 次 · 消耗 1 张券</button><button class="secondary" type="submit" name="action" value="refresh">重新登录 / 刷新</button></form></section>
{{if .Last.ID}}<section class="panel"><h2>主奖励 · {{if .Last.Name}}{{.Last.Name}}{{else}}{{.Last.ID}}{{end}}</h2><p><code>{{.Last.ID}}</code> · {{.Last.Kind}} · 古神徽记 +{{.Last.Bonus}}</p><p class="muted">实例 <code>{{.Last.Instance}}</code> · 修订号 {{.Last.Revision}}</p>{{if .Verified}}<p class="ok">已核对：常驻券 −1，徽记 +1；重新登录后仍持有该实例。</p>{{end}}</section>{{end}}
{{if .Problem}}<p class="panel warn" role="alert">{{.Problem}}</p>{{end}}<p class="muted">只有点击「召唤 1 次」才发送抽卡请求。请求不会自动重试。</p></main></html>`

var uiPage = template.Must(template.New("page").Parse(page))

type testUI struct {
	mu                         sync.Mutex
	api                        *apiClient
	listen                     string
	names                      map[string]string
	token                      string
	attempted, ready, verified bool
	state                      snapshot
	last                       result
	problem                    string
}

func (u *testUI) refresh(r *http.Request) {
	u.attempted = true
	state, err := u.api.login(r.Context())
	u.ready = err == nil
	if err != nil {
		u.problem = "登录读取失败：" + err.Error()
		return
	}
	u.state = state
	u.problem = ""
}

func (u *testUI) submit(r *http.Request) {
	before := u.state
	u.verified = false
	u.last = result{}
	u.problem = ""
	u.ready = false
	drawn, err := u.api.draw(r.Context(), before.Counter)
	if err != nil {
		var status apiStatus
		if errors.As(err, &status) && status == http.StatusConflict {
			u.problem = "服务拒绝本次抽卡（HTTP 409：余票不足或重复服装）。请重新登录核对余额，客户端没有重试。"
		} else {
			u.problem = "未能确认抽卡结果：" + err.Error() + "。请重新登录核对余额，不要连续提交。"
		}
		return
	}
	drawn.Name = u.names[drawn.ID]
	u.last = drawn
	after, err := u.api.login(r.Context())
	if err != nil {
		u.problem = "收到奖励，但重新登录核对失败：" + err.Error()
		return
	}
	u.state = after
	if err := verifyResult(before, after, drawn); err != nil {
		u.problem = "请核对本次交易：" + err.Error()
		return
	}
	u.ready, u.verified = true, true
}

func (u *testUI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != u.listen {
		http.Error(w, "unexpected host", http.StatusBadRequest)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	u.mu.Lock()
	defer u.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		if !u.attempted {
			u.refresh(r)
		}
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("token")), []byte(u.token)) != 1 {
			http.Error(w, "表单已失效，请打开首页刷新。", http.StatusForbidden)
			return
		}
		switch r.PostForm.Get("action") {
		case "draw":
			if !u.ready || !u.state.canDraw() {
				http.Error(w, "当前状态不允许抽卡", http.StatusConflict)
				return
			}
			// Rotate the form token before a non-idempotent request.
			u.token = randomToken()
			u.submit(r)
		case "refresh":
			u.token = randomToken()
			u.refresh(r)
		default:
			http.Error(w, "未知操作", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	data := struct {
		Endpoint, Token, Problem           string
		State                              snapshot
		Last                               result
		Ready, CanDraw, Mismatch, Verified bool
	}{u.api.base, u.token, u.problem, u.state, u.last, u.ready, u.ready && u.state.canDraw(), u.ready && u.state.Pool != u.state.Inventory, u.verified}
	if err := uiPage.Execute(w, data); err != nil {
		log.Print(err)
	}
}

func randomToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func loadNames(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || len(rows[0]) < 5 || rows[0][0] != "id" || rows[0][4] != "name_zh" {
		return nil, fmt.Errorf("未知的道具表格式")
	}
	names := make(map[string]string)
	for _, row := range rows[1:] {
		names[row[0]] = row[4]
	}
	return names, nil
}

func main() {
	endpoint := flag.String("api", "https://127.0.0.1:8443", "offline API endpoint (HTTPS loopback IP)")
	ca := flag.String("ca", "", "offline server CA PEM file (required)")
	table := flag.String("items", "", "optional items.csv for reward display names")
	listen := flag.String("listen", "127.0.0.1:8093", "local UI listen address (loopback IP only)")
	flag.Parse()
	log.SetFlags(0)
	if *ca == "" {
		log.Fatal("-ca is required")
	}
	api, err := newAPI(*endpoint, *ca)
	if err != nil {
		log.Fatal(err)
	}
	host, _, err := net.SplitHostPort(*listen)
	addr, ipErr := netip.ParseAddr(host)
	if err != nil || ipErr != nil || !addr.IsLoopback() {
		log.Fatal("-listen must use a loopback IP and port")
	}
	var names map[string]string
	if *table != "" {
		names, err = loadNames(*table)
		if err != nil {
			log.Fatal(err)
		}
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	defer ln.Close()
	ui := &testUI{api: api, listen: ln.Addr().String(), names: names, token: randomToken()}
	server := &http.Server{Handler: ui, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 30 * time.Second}
	log.Printf("Test client: http://%s/ (API: %s)", ui.listen, api.base)
	log.Fatal(server.Serve(ln))
}
