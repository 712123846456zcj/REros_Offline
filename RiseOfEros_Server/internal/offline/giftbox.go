package offline

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// AccessoryPack GiftBox rewards exported from the client's SETTINGS_DATASET.
//
//go:embed tables/accessory_giftboxes.csv
var accessoryGiftboxTables embed.FS

type giftboxReward struct {
	ID    string
	Type  string
	Count uint64
}

func loadAccessoryGiftboxes() (map[string][]giftboxReward, error) {
	file, err := accessoryGiftboxTables.Open("tables/accessory_giftboxes.csv")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	rows, err := parseCSVMap(file)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]giftboxReward)
	for _, row := range rows {
		id, itemID, itemType := row["giftbox_id"], row["item_id"], row["item_type"]
		count, err := strconv.ParseUint(row["quantity"], 10, 32)
		if err != nil || id == "" || itemID == "" || itemType == "" || count == 0 {
			return nil, fmt.Errorf("invalid accessory giftbox reward: %v", row)
		}
		out[id] = append(out[id], giftboxReward{ID: itemID, Type: itemType, Count: count})
	}
	return out, nil
}

func (s *Server) commitGiftboxRedeemLocked(id string) ([]byte, int, error) {
	rewards, ok := s.giftboxes[id]
	if !ok || len(rewards) == 0 {
		return nil, http.StatusNotFound, fmt.Errorf("giftbox %q not found", id)
	}
	inventory, err := Inventory(s.loginBody)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	var quantity uint64
	for _, item := range inventory {
		if item.ID == id {
			quantity = item.Count
			break
		}
	}
	if quantity == 0 {
		return nil, http.StatusConflict, fmt.Errorf("giftbox %q not in inventory", id)
	}
	if quantity > uint64(^uint64(0)>>1) {
		return nil, http.StatusConflict, errors.New("giftbox quantity out of range")
	}

	login, _, err := GiveItem(s.loginBody, id, "GiftBox", -1)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	records := make([][]byte, 0, len(rewards))
	for _, reward := range rewards {
		if reward.Count > uint64(^uint64(0)>>1) {
			return nil, http.StatusInternalServerError, fmt.Errorf("giftbox %q reward quantity out of range", id)
		}
		login, _, err = GiveItem(login, reward.ID, reward.Type, int64(reward.Count))
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		records = append(records, gachaRewardRecordCount(reward.ID, reward.Type, reward.Count, nil))
	}

	top, blocks, err := splitBlk2(login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	updated := rebuildBlk2(top, blocks)
	if synced, syncBlocks, changed := s.syncErosAfterGrantLocked(updated); changed {
		updated, blocks = synced, syncBlocks
	} else if _, syncBlocks, syncErr := splitBlk2(updated); syncErr == nil {
		blocks = syncBlocks
	}
	if refreshed, refreshErr := s.refreshGachaAffordable(updated); refreshErr == nil {
		updated = refreshed
		if _, refreshedBlocks, splitErr := splitBlk2(updated); splitErr == nil {
			blocks = refreshedBlocks
		}
	}
	invIdx := findInventoryBlock(blocks)
	if invIdx < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}

	group := []byte(nil)
	for _, record := range records {
		group = pbwire.AppendBytes(group, 1, record)
	}
	delta := pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, group))
	delta = pbwire.AppendBytes(delta, 2, blocks[invIdx].Data)
	if erosIdx, _, _, erosErr := loginModule(blocks, erosModuleNumber); erosErr == nil && erosIdx >= 0 {
		delta = appendModuleDelta(delta, blocks, erosModuleNumber)
	}
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	delta = pbwire.AppendUvarint(delta, 5, 1)
	return delta, http.StatusOK, nil
}

func (s *Server) handleGiftboxRedeem(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	id, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/v1/giftbox/redeem/"))
	if err != nil || id == "" || strings.Contains(id, "/") {
		http.Error(w, "invalid giftbox id", http.StatusBadRequest)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 64<<10))
	s.mu.Lock()
	delta, status, err := s.commitGiftboxRedeemLocked(id)
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("giftbox redeem rejected", "giftbox", id, "status", status, "err", err)
		http.Error(w, err.Error(), status)
		return
	}
	s.log.Info("giftbox redeemed", "giftbox", id, "rewards", len(s.giftboxes[id]), "resp_bytes", len(delta), "at", time.Now().Unix())
	writeProto(w, delta)
}
