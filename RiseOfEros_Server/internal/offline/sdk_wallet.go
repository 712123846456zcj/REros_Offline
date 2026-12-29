package offline

import (
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const sdkWalletPath = "/api/v2/user"

type sdkWalletUser struct {
	UserID string `json:"userId"`
	Coins  int32  `json:"coins"`
	Guest  bool   `json:"guest"`
}

type sdkWalletResponse struct {
	Status     string        `json:"status"`
	Data       sdkWalletUser `json:"data"`
	ServerTime int64         `json:"serverTime"`
}

func (s *Server) handleSDKWallet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		http.Error(w, "local SDK endpoint", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.currentSDKWallet()
	if err != nil {
		s.log.Warn("local SDK wallet unavailable", "err", err)
		http.Error(w, "local wallet unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sdkWalletResponse{
		Status: "SUCCESS", Data: user, ServerTime: time.Now().UnixMilli(),
	})
}

func (s *Server) currentSDKWallet() (sdkWalletUser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var player struct {
		Identities struct {
			Erolabs struct{ ID, Mode string }
		}
	}
	if err := json.Unmarshal(s.sdkPlayerJSON, &player); err != nil {
		return sdkWalletUser{}, errors.New("invalid local player projection")
	}
	identity := player.Identities.Erolabs
	if identity.ID == "" || identity.Mode == "" {
		return sdkWalletUser{}, errors.New("missing local SDK identity")
	}
	coins, err := sdkWalletCoins(s.loginBody)
	if err != nil {
		return sdkWalletUser{}, err
	}
	return sdkWalletUser{UserID: identity.ID, Coins: coins, Guest: identity.Mode == "guest"}, nil
}

func sdkWalletCoins(login []byte) (int32, error) {
	_, blocks, err := splitBlk2(login)
	if err != nil {
		return 0, err
	}
	idx, _, wallet, err := loginModule(blocks, 3)
	if err != nil {
		return 0, err
	}
	if idx < 0 {
		return 0, errors.New("missing local inventory")
	}
	entries, err := pbwire.Decode(wallet)
	if err != nil {
		return 0, err
	}
	var coins int32
	found := false
	for _, entry := range entries {
		if entry.Num != 1 || entry.Wire != 2 {
			continue
		}
		fields, err := pbwire.Decode(entry.Data)
		if err != nil {
			return 0, err
		}
		if string(sdkWalletBytes(fields, 1)) != "ecoin" {
			continue
		}
		if found {
			return 0, errors.New("duplicate ECoin balance")
		}
		found = true
		item := sdkWalletBytes(fields, 2)
		if len(item) == 0 {
			return 0, errors.New("missing ECoin item")
		}
		itemFields, err := pbwire.Decode(item)
		if err != nil {
			return 0, err
		}
		if string(sdkWalletBytes(itemFields, 2)) != "Ecoin" {
			return 0, errors.New("invalid ECoin item type")
		}
		countSeen := false
		for _, f := range itemFields {
			if f.Num != 3 {
				continue
			}
			if countSeen || f.Wire != 0 || f.Var > math.MaxInt32 {
				return 0, errors.New("invalid SDK ECoin balance")
			}
			countSeen = true
			coins = int32(f.Var)
		}
	}
	return coins, nil
}

func sdkWalletBytes(fields []pbwire.Field, num int) []byte {
	for _, f := range fields {
		if f.Num == num && f.Wire == 2 {
			return f.Data
		}
	}
	return nil
}
