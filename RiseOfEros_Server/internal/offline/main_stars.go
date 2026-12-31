package offline

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

//go:embed tables/main_star_rewards.csv
var starRewardsCSV []byte

type starTier struct {
	chapter string
	stars   uint64
}

var mainStarRewards = func() map[starTier]shopItem {
	rows, err := parseCSVMap(bytes.NewReader(starRewardsCSV))
	if err != nil || len(rows) != 151 {
		panic("invalid chapter star table")
	}
	rewards := make(map[starTier]shopItem, len(rows))
	for _, row := range rows {
		stars, e1 := strconv.ParseUint(row["stars"], 10, 31)
		count, e2 := strconv.ParseUint(row["count"], 10, 31)
		key := starTier{row["chapter"], stars}
		if e1 != nil || e2 != nil || stars == 0 || count == 0 || key.chapter == "" || row["id"] == "" || row["kind"] == "" || rewards[key].Count != 0 {
			panic("invalid chapter star reward")
		}
		rewards[key] = shopItem{row["id"], row["kind"], count}
	}
	return rewards
}()

// Validate and stage the whole change under the same lock as the inventory commit.
func (s *Server) progressHandler(stage func(*itemGrant, string, []byte) (int, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		nonce, nonceErr := purchaseNonce(r)
		if err != nil || nonceErr != nil || len(body) == 0 {
			http.Error(w, "invalid progress request", 400)
			return
		}
		s.mu.Lock()
		var delta []byte
		status := http.StatusInternalServerError
		if max(s.rev, nonce) >= math.MaxInt32 {
			status, err = 409, errors.New("revision exhausted")
		} else {
			var tx *itemGrant
			tx, err = newItemGrant(s, s.loginBody, uint64(time.Now().Unix()))
			if err == nil {
				status, err = stage(tx, r.PathValue("uid"), body)
			}
			if err == nil {
				delta, status, err = tx.commit(nonce)
			}
		}
		s.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/player/artifact/") || strings.HasPrefix(r.URL.Path, "/player/equipment/") {
			s.log.Info("artifact progress body", "path", r.URL.Path, "len", len(body), "hex", hex.EncodeToString(body))
		}
		if err != nil {
			s.log.Warn("progress rejected", "path", r.URL.Path, "status", status, "err", err)
			http.Error(w, err.Error(), status)
			return
		}
		s.log.Info("progress settled", "path", r.URL.Path, "resp_bytes", len(delta))
		writeProto(w, delta)
	}
}

func requestedStars(body []byte) (string, []uint64, error) {
	invalid := errors.New("invalid chapter star request")
	fs, err := pbwire.Decode(body)
	if err != nil {
		return "", nil, invalid
	}
	var chapter string
	var stars []uint64
	for _, f := range fs {
		switch {
		case f.Num == 1 && f.Wire == 2 && chapter == "" && len(f.Data) > 0:
			chapter = string(f.Data)
		case f.Num == 2 && f.Wire == 0:
			stars = append(stars, f.Var)
		case f.Num == 2 && f.Wire == 2:
			for data := f.Data; len(data) > 0; {
				v, n := binary.Uvarint(data)
				if n <= 0 {
					return "", nil, invalid
				}
				stars = append(stars, v)
				data = data[n:]
			}
		default:
			return "", nil, invalid
		}
	}
	if chapter == "" || len(stars) == 0 || len(stars) > 3 {
		return "", nil, invalid
	}
	return chapter, stars, nil
}

func rewriteMainChapters(campaign []byte, fn func([]byte) ([]byte, bool)) ([]byte, bool) {
	return rewriteProjectionChildren(campaign, 1, func(group []byte) ([]byte, bool) {
		return rewriteProjectionChildren(group, 2, func(chapters []byte) ([]byte, bool) { return rewriteProjectionChildren(chapters, 1, fn) })
	})
}

func (s *Server) redeemMainStarsLocked(tx *itemGrant, _ string, body []byte) (int, error) {
	chapter, stars, err := requestedStars(body)
	if err != nil {
		return 400, err
	}
	pending := map[uint64]bool{}
	for _, n := range stars {
		if pending[n] || mainStarRewards[starTier{chapter, n}].Count == 0 {
			return 400, errors.New("unknown or duplicate star tier")
		}
		pending[n] = true
	}
	campaign := gachaBytes(loginModuleBlock(tx.login, 11), 11)
	campaign, _ = clearCampaignModule(campaign, s.clearedStageIDsLocked()...)
	updated, _ := rewriteMainChapters(campaign, func(ch []byte) ([]byte, bool) {
		if protoStringField(ch, 1) != chapter {
			return ch, false
		}
		total := stageVar(ch, 5)
		return rewriteProjectionChildren(ch, 4, func(tier []byte) ([]byte, bool) {
			n := stageVar(tier, 1)
			if !pending[n] || total < n || stageVar(tier, 2) != 0 {
				return tier, false
			}
			delete(pending, n)
			return setVarintField(tier, 2, 1)
		})
	})
	if len(pending) != 0 {
		return 409, errors.New("star reward unavailable or already claimed")
	}
	for _, n := range stars {
		if err := tx.grant(mainStarRewards[starTier{chapter, n}]); err != nil {
			return 500, err
		}
	}
	tx.modules[11] = updated
	return 200, nil
}

// Keep the tutorial map's story/guide nodes, but never forget a redeemed tier.
func projectClaimedStars(delta, login []byte) []byte {
	claimed := map[starTier]bool{}
	rewriteMainChapters(gachaBytes(loginModuleBlock(login, 11), 11), func(ch []byte) ([]byte, bool) {
		id := protoStringField(ch, 1)
		for _, f := range mustFields(ch) {
			if f.Num == 4 && f.Wire == 2 && stageVar(f.Data, 2) == 1 {
				claimed[starTier{id, stageVar(f.Data, 1)}] = true
			}
		}
		return ch, false
	})
	if len(claimed) == 0 {
		return delta
	}
	out, _ := rewriteProjectionChildren(delta, 2, func(block []byte) ([]byte, bool) {
		return rewriteProjectionChildren(block, 11, func(campaign []byte) ([]byte, bool) {
			return rewriteMainChapters(campaign, func(ch []byte) ([]byte, bool) {
				id := protoStringField(ch, 1)
				return rewriteProjectionChildren(ch, 4, func(tier []byte) ([]byte, bool) {
					if claimed[starTier{id, stageVar(tier, 1)}] {
						return setVarintField(tier, 2, 1)
					}
					return tier, false
				})
			})
		})
	})
	return out
}
