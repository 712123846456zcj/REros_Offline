package offline

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

//go:embed tables/giftboxes.csv
var giftboxTable string

const maxBoxCount = 100

type giftboxReward struct {
	shopItem
	weight uint64
}

type giftboxDefinition struct {
	rewards          []giftboxReward
	random, shopAuto bool
	clientDefined    bool // GiftBoxSetting exists; description-only fallbacks cannot be previewed.
	totalWeight      uint64
}

func loadGiftboxes() (map[string]giftboxDefinition, error) {
	rows, err := parseCSVMap(strings.NewReader(giftboxTable))
	if err != nil {
		return nil, err
	}
	out := make(map[string]giftboxDefinition)
	for _, row := range rows {
		id, itemID, kind := row["giftbox_id"], row["item_id"], row["item_type"]
		mode, auto := row["mode"], row["shop_auto"]
		source := row["source"]
		if source != "GiftBox" && source != "item-description" {
			return nil, fmt.Errorf("unknown giftbox source for %s", id)
		}
		count, err := strconv.ParseUint(row["quantity"], 10, 32)
		weight, werr := strconv.ParseUint(row["weight"], 10, 32)
		if err != nil || werr != nil || id == "" || itemID == "" || kind == "" || count == 0 || weight == 0 || (mode != "all" && mode != "random") || (auto != "0" && auto != "1") {
			return nil, fmt.Errorf("invalid giftbox reward: %v", row)
		}
		box, ok := out[id]
		if ok && (box.clientDefined != (source == "GiftBox") || box.random != (mode == "random") || box.shopAuto != (auto == "1")) {
			return nil, fmt.Errorf("inconsistent giftbox mode for %s", id)
		}
		box.clientDefined = source == "GiftBox"
		box.random, box.shopAuto = mode == "random", auto == "1"
		box.rewards = append(box.rewards, giftboxReward{shopItem{itemID, kind, count}, weight})
		box.totalWeight += weight
		out[id] = box
	}
	return out, nil
}

func (b giftboxDefinition) pick(roll uint64) shopItem {
	for _, r := range b.rewards {
		if roll < r.weight {
			return r.shopItem
		}
		roll -= r.weight
	}
	panic("giftbox roll outside configured weight")
}

func (b giftboxDefinition) expand(count uint64) []shopItem {
	out := make([]shopItem, 0, count)
	if b.random {
		for i := uint64(0); i < count; i++ {
			out = append(out, b.pick(rand.Uint64N(b.totalWeight)))
		}
	} else {
		for _, r := range b.rewards {
			item := r.shopItem
			item.Count *= count // table counts are uint32; callers cap box count
			out = append(out, item)
		}
	}
	return out
}

func giftboxRedeemCount(body []byte) (uint64, error) {
	if len(body) == 0 {
		return 1, nil
	}
	fields, err := pbwire.Decode(body)
	if err != nil || len(fields) != 1 || fields[0].Num != 1 || fields[0].Wire != 0 || fields[0].Var < 1 || fields[0].Var > maxBoxCount {
		return 0, errors.New("invalid giftbox quantity")
	}
	return fields[0].Var, nil
}

func (s *Server) commitGiftboxRedeemLocked(id string, count, now, nonce uint64) ([]byte, int, error) {
	if count == 0 || count > maxBoxCount {
		return nil, http.StatusBadRequest, errors.New("invalid giftbox quantity")
	}
	if max(s.rev, nonce) >= math.MaxInt32 {
		return nil, http.StatusConflict, errors.New("giftbox revision exhausted")
	}
	box, ok := s.giftboxes[id]
	if !ok {
		return nil, http.StatusNotFound, fmt.Errorf("giftbox %q not found", id)
	}
	txn, err := newItemGrant(s, s.loginBody, now)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if !txn.canSpend(id, "GiftBox", count) {
		return nil, http.StatusConflict, fmt.Errorf("not enough giftbox %q", id)
	}
	if err := txn.changeStack(id, "GiftBox", -int64(count)); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	for _, r := range box.expand(count) {
		if err := txn.grant(r); err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	return txn.commit(nonce)
}

func (s *Server) handleGiftboxRedeem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	id, err := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/v1/giftbox/redeem/"))
	if err != nil || id == "" || strings.Contains(id, "/") {
		http.Error(w, "invalid giftbox id", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32))
	if err != nil {
		http.Error(w, "invalid giftbox request", http.StatusBadRequest)
		return
	}
	count, err := giftboxRedeemCount(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	nonce, err := purchaseNonce(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	delta, status, err := s.commitGiftboxRedeemLocked(id, count, uint64(time.Now().Unix()), nonce)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("giftbox redeem rejected", "giftbox", id, "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("giftbox redeemed", "giftbox", id, "count", count, "resp_bytes", len(delta))
	writeProto(w, delta)
}
