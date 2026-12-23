// Package app 组装并运行服务端的各个监听面。
package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/eros-offline/riseofeseros/internal/config"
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
	errCh := make(chan error, 2)

	httpLn, err := net.Listen("tcp", a.cfg.HTTP.Addr)
	if err != nil {
		return err
	}
	gameLn, err := net.Listen("tcp", a.cfg.Game.Addr)
	if err != nil {
		_ = httpLn.Close()
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	srv := &http.Server{Handler: mux}

	go func() {
		a.log.Info("http listening", "addr", httpLn.Addr().String())
		if err := srv.Serve(httpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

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
