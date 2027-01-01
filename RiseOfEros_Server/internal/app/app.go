// Package app 组装并运行服务端的各个监听面。
package app

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/eros-offline/riseofeseros/internal/config"
	"github.com/eros-offline/riseofeseros/internal/offline"
)

// App 持有运行期的共享依赖。
type App struct {
	cfg config.Config
	log *slog.Logger
}

// New 构造 App。
func New(cfg config.Config, log *slog.Logger) *App {
	return &App{cfg: cfg, log: log}
}

// Run 启动 HTTP 管理面与游戏协议探针，直到 ctx 取消。
func (a *App) Run(ctx context.Context) error {
	errCh := make(chan error, 3)

	httpLn, err := net.Listen("tcp", a.cfg.HTTP.Addr)
	if err != nil {
		return err
	}
	gameLn, err := net.Listen("tcp", a.cfg.Game.Addr)
	if err != nil {
		_ = httpLn.Close()
		return err
	}

	var cdnProvider atomic.Pointer[offline.Server]
	var offHandler atomic.Pointer[http.Handler]
	sdkHTTP := func(w http.ResponseWriter, r *http.Request) {
		if h := offHandler.Load(); h != nil {
			(*h).ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	// Erolabs SDK 初始化走明文 HTTP；本地 APIConfig 把它的 conf/api/v2 指到本机 8080，
	// 这些请求交给离线回放面处理（登录、钱包等 JSON 路由在那边）。
	mux.HandleFunc("/conf/v2/", sdkHTTP)
	mux.HandleFunc("/api/v2/", sdkHTTP)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if off := cdnProvider.Load(); off != nil && off.ServeOfflineCDN(w, r) {
			return
		}
		if r.URL.Path != "/" {
			a.log.Info("http8080 unmatched", "method", r.Method, "uri", r.URL.RequestURI(), "ua", r.UserAgent())
			http.NotFound(w, r)
			return
		}
		if r.URL.RawQuery != "" {
			a.log.Info("http8080 root query", "uri", r.URL.RequestURI(), "ua", r.UserAgent())
		}
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Handler: mux}

	go func() {
		a.log.Info("http listening", "addr", httpLn.Addr().String())
		if err := srv.Serve(httpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	// 离线回放面（HTTPS + 自签证书）。replay 数据缺失时只记日志继续跑其它面。
	var apiSrv, gmSrv *http.Server
	if a.cfg.API.Addr != "" {
		off, oerr := offline.New(a.cfg.DataDir, a.log)
		if oerr != nil {
			a.log.Warn("offline api disabled", "err", oerr)
		} else if tlsCfg, terr := offline.LoadOrCreateTLS(filepath.Join(a.cfg.DataDir, "certs")); terr != nil {
			a.log.Warn("offline api disabled: tls", "err", terr)
		} else if apiLn, lerr := net.Listen("tcp", a.cfg.API.Addr); lerr != nil {
			_ = httpLn.Close()
			_ = gameLn.Close()
			return lerr
		} else {
			// 活动到期时间自动顺延（客户端静态表 SETTINGS_DATASET 的副本与 anvil 缓存）。
			off.RollOfflineSettingsTimes(time.Now())
			if ierr := off.LoadItemTable(filepath.Join(a.cfg.DataDir, "tables", "items.csv")); ierr != nil {
				a.log.Warn("gm item table not loaded", "err", ierr)
			} else {
				a.log.Info("gm item table loaded", "rows", len(off.Items()))
			}
			if xerr := off.LoadExchangeTable(filepath.Join(a.cfg.DataDir, "tables", "item_exchange.csv")); xerr != nil {
				a.log.Warn("exchange table not loaded", "err", xerr)
			} else {
				a.log.Info("exchange table loaded", "rows", len(off.ExchangeRows()))
			}
			if lerr := off.LoadPlayerLevels(filepath.Join(a.cfg.DataDir, "tables", "player_levels.csv")); lerr != nil {
				a.log.Warn("player level table not loaded", "err", lerr)
			} else {
				a.log.Info("player level table loaded")
			}
			if verr := off.LoadVipLevels(filepath.Join(a.cfg.DataDir, "tables", "vip_levels.csv")); verr != nil {
				a.log.Warn("vip level table not loaded", "err", verr)
			} else {
				a.log.Info("vip level table loaded", "rows", off.VipLevelsCount())
			}
			if eerr := off.LoadStageExp(filepath.Join(a.cfg.DataDir, "tables", "stage_exp.csv")); eerr != nil {
				a.log.Warn("stage exp table not loaded", "err", eerr)
			} else {
				a.log.Info("stage exp table loaded", "rows", off.StageExpCount())
			}
			if serr := off.LoadBattleSuitExp(filepath.Join(a.cfg.DataDir, "tables", "battle_suit_exp_to_level.csv"), filepath.Join(a.cfg.DataDir, "tables", "battle_suit_exp_items.csv")); serr != nil {
				a.log.Warn("battle suit exp table not loaded", "err", serr)
			} else {
				a.log.Info("battle suit exp table loaded", "levels", off.BattleSuitExpRows())
			}
			if qerr := off.LoadEquipmentTables(filepath.Join(a.cfg.DataDir, "tables")); qerr != nil {
				a.log.Warn("equipment table not loaded", "err", qerr)
			} else {
				a.log.Info("equipment table loaded", "rows", off.EquipmentRows())
				if n, merr := off.FixLegacyEquipmentStats(); merr != nil {
					a.log.Warn("equipment stats migration failed", "err", merr)
				} else if n > 0 {
					a.log.Info("equipment stats migrated", "items", n)
				}
			}
			if n, merr := off.FixBattleSuitSlots(); merr != nil {
				a.log.Warn("battle suit slot migration failed", "err", merr)
			} else if n > 0 {
				a.log.Info("battle suit slots migrated", "suits", n)
			}
			if n, derr := off.FixDuplicateBattleSuits(); derr != nil {
				a.log.Warn("duplicate battle suit migration failed", "err", derr)
			} else if n > 0 {
				a.log.Info("duplicate battle suits converted", "removed", n)
			}
			if n, oerr := off.SyncOutfitsFromInventory(uint64(time.Now().Unix())); oerr != nil {
				a.log.Warn("outfit instance migration failed", "err", oerr)
			} else if n > 0 {
				a.log.Info("outfit instances migrated", "items", n)
			}
			if n, ferr := off.FixOutfitsModule(uint64(time.Now().Unix())); ferr != nil {
				a.log.Warn("outfit module layout migration failed", "err", ferr)
			} else if n > 0 {
				a.log.Info("outfit module layout migrated", "items", n)
			}
			if n, perr := off.PruneInventoryLeftovers(); perr != nil {
				a.log.Warn("inventory prune failed", "err", perr)
			} else if n > 0 {
				a.log.Info("inventory leftovers pruned", "items", n)
			}
			cdnProvider.Store(off)
			h := off.Handler()
			offHandler.Store(&h)
			apiSrv = &http.Server{Handler: h, TLSConfig: tlsCfg}
			go func() {
				a.log.Info("offline api listening", "addr", apiLn.Addr().String())
				if err := apiSrv.Serve(tls.NewListener(apiLn, tlsCfg)); err != nil && !errors.Is(err, http.ErrServerClosed) {
					errCh <- err
				}
			}()
			if a.cfg.GM.Addr != "" {
				if gmLn, gerr := net.Listen("tcp", a.cfg.GM.Addr); gerr != nil {
					a.log.Warn("gm disabled", "err", gerr)
				} else {
					gmSrv = &http.Server{Handler: off.GMHandler()}
					go func() {
						a.log.Info("gm listening", "addr", gmLn.Addr().String())
						if err := gmSrv.Serve(gmLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
							errCh <- err
						}
					}()
				}
			}
		}
	}

	go func() {
		a.log.Info("game probe listening", "addr", gameLn.Addr().String())
		for {
			conn, err := gameLn.Accept()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				errCh <- err
				return
			}
			go a.probe(conn)
		}
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		if apiSrv != nil {
			_ = apiSrv.Shutdown(shutdownCtx)
		}
		if gmSrv != nil {
			_ = gmSrv.Shutdown(shutdownCtx)
		}
		_ = gameLn.Close()
		return nil
	case err := <-errCh:
		return err
	}
}

// probe 在协议确定前记录客户端发来的第一个包，用于分层分析。
func (a *App) probe(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		a.log.Debug("probe read failed", "remote", conn.RemoteAddr().String(), "err", err)
		return
	}
	limit := a.cfg.ProbeHexLimit
	if limit <= 0 || limit > n {
		limit = n
	}
	a.log.Info("probe rx",
		"remote", conn.RemoteAddr().String(),
		"len", n,
		"hex", hex.EncodeToString(buf[:limit]),
	)
}
