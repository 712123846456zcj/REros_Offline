// Package config 负责服务端配置的加载与默认值。
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Server 描述单个监听面的地址。
type Server struct {
	Addr string `json:"addr"`
}

// Config 是服务端运行配置。字段以 JSON 存储，避免引入外部依赖。
type Config struct {
	// DataDir 是存档与静态表的根目录，相对路径以配置文件所在目录为基准。
	DataDir string `json:"data_dir"`
	// HTTP 是管理/健康检查用的 HTTP 面。
	HTTP Server `json:"http"`
	// Game 是游戏协议用的 TCP 面（协议未确定前为裸读探针）。
	Game Server `json:"game"`
	// API 是离线回放面（HTTPS，自签证书），空地址表示不启用。
	API Server `json:"api"`
	// GM 是 GM 工具面（HTTP 网页），空地址表示不启用。
	GM Server `json:"gm"`
	// LogLevel 支持 debug / info / warn / error。
	LogLevel string `json:"log_level"`
	// ProbeHexLimit 是裸读探针单条日志最多打印的字节数。
	ProbeHexLimit int `json:"probe_hex_limit"`
}

// Default 返回本地开发默认配置。
func Default() Config {
	return Config{
		DataDir:       "data",
		HTTP:          Server{Addr: "127.0.0.1:8080"},
		Game:          Server{Addr: "127.0.0.1:7777"},
		API:           Server{Addr: "127.0.0.1:8443"},
		GM:            Server{Addr: "127.0.0.1:8082"},
		LogLevel:      "info",
		ProbeHexLimit: 256,
	}
}

// Load 读取配置文件，缺失字段用默认值补齐。文件不存在时返回默认配置。
func Load(path string) (Config, error) {
	cfg := Default()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, err
	}
	if cfg.DataDir != "" && !filepath.IsAbs(cfg.DataDir) {
		cfg.DataDir = filepath.Join(filepath.Dir(path), cfg.DataDir)
	}
	return cfg, nil
}
