package offline

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// itemGrant stages a shop purchase or a box redemption. None of the candidate
// state, including new instances and the revision, is published before commit.
type itemGrant struct {
	s         *Server
	login     []byte
	now       uint64
	inventory map[string]InvItem
	modules   map[int][]byte
	uids      map[int]map[string]bool
	suits     map[string][]byte
	outfits   []string
	records   [][]byte
}

func newItemGrant(s *Server, login []byte, now uint64) (*itemGrant, error) {
	items, err := Inventory(login)
	if err != nil {
		return nil, err
	}
	t := &itemGrant{s: s, login: login, now: now, inventory: make(map[string]InvItem, len(items)), modules: make(map[int][]byte), uids: make(map[int]map[string]bool)}
	for _, item := range items {
		if _, exists := t.inventory[item.ID]; exists {
			return nil, fmt.Errorf("duplicate inventory entry %q", item.ID)
		}
		t.inventory[item.ID] = item
	}
	return t, nil
}

func (t *itemGrant) canSpend(id, kind string, qty uint64) bool {
	it, ok := t.inventory[id]
	return ok && it.Type == kind && it.Count >= qty && it.Count <= math.MaxInt64
}

func (t *itemGrant) changeStack(id, kind string, change int64) error {
	it, exists := t.inventory[id]
	if id == "" || kind == "" || (exists && it.Type != kind) {
		return fmt.Errorf("invalid inventory class for %q", id)
	}
	if it.Count > math.MaxInt64 || (change > 0 && it.Count > uint64(math.MaxInt64-change)) || (change < 0 && !t.canSpend(id, kind, uint64(-change))) {
		return fmt.Errorf("inventory quantity out of range for %q", id)
	}
	login, item, err := GiveItem(t.login, id, kind, change)
	if err != nil {
		return err
	}
	t.login = login
	if item.Count == 0 {
		delete(t.inventory, id)
	} else {
		t.inventory[id] = item
	}
	return nil
}

func (t *itemGrant) stackReward(id, kind string, qty uint64) error {
	if err := t.changeStack(id, kind, int64(qty)); err != nil {
		return err
	}
	t.records = append(t.records, gachaRewardRecordCount(id, kind, qty, nil))
	return nil
}

func (t *itemGrant) grant(r shopItem) error {
	if r.ID == "" || r.Kind == "" || r.Count == 0 || r.Count > math.MaxInt64 {
		return errors.New("invalid reward")
	}
	var mod int
	switch r.Kind {
	case "BattleSuit":
		mod = 5
	case "Artifact":
		mod = 7
	case "Equipment":
		mod = 8
	case "Outfit":
		t.outfits = append(t.outfits, r.ID)
		return t.stackReward(r.ID, r.Kind, r.Count)
	default:
		return t.stackReward(r.ID, r.Kind, r.Count)
	}
	if r.Count > maxBoxCount {
		return errors.New("too many instances in one reward")
	}
	module, ok := t.modules[mod]
	if !ok {
		_, blocks, err := splitBlk2(t.login)
		if err != nil {
			return err
		}
		idx, _, raw, err := loginModule(blocks, mod)
		if err != nil || idx < 0 {
			return fmt.Errorf("reward module %d missing or malformed", mod)
		}
		module = append([]byte(nil), raw...)
		if mod == 5 {
			t.suits = ownedSuitStates(module)
		} else {
			t.uids[mod] = make(map[string]bool)
			for _, e := range gachaEntriesOf(module) {
				t.uids[mod][protoStringField(e.Data, 1)] = true
			}
		}
		t.modules[mod] = module
	}
	for i := uint64(0); i < r.Count; i++ {
		uid := r.ID
		var state, popup []byte
		var err error
		if mod == 5 {
			if owned := t.suits[r.ID]; owned != nil {
				id, qty, err := t.s.duplicateSuitInscription(r.ID, owned, suitEnergyPerDup)
				if err != nil {
					return err
				}
				if err := t.stackReward(id, suitEnergyKind, qty); err != nil {
					return err
				}
				continue
			}
		}
		switch mod {
		case 5, 7:
			template := t.s.gachaPlay2Body
			if mod == 7 {
				uid, err = newArtifactUID(t.uids[mod])
				if err != nil {
					return err
				}
				template = t.s.gachaPlayBody
			}
			level := max(t.s.rewardLevel(r.ID, r.Kind), 0)
			state, popup, err = makeGachaInstance(template, gachaReward{id: r.ID, kind: r.Kind, count: 1}, uid, strconv.Itoa(level), t.now)
		case 8:
			uid, err = newEquipmentUID(t.uids[mod])
			if err != nil {
				return err
			}
			state, err = t.s.newEquipmentState(r.ID, uid, t.now)
			popup = pbwire.AppendUvarint(append([]byte(nil), state...), 6, 1)
		}
		if err != nil {
			return err
		}
		if mod == 5 {
			t.suits[r.ID] = state
		} else {
			t.uids[mod][uid] = true
		}
		module = pbwire.AppendBytes(module, 1, gachaEntry(uid, state))
		t.records = append(t.records, gachaRewardRecord(r.ID, r.Kind, popup))
	}
	t.modules[mod] = module
	return nil
}

func (t *itemGrant) commit(nonce uint64) ([]byte, int, error) {
	s := t.s
	top, blocks, err := splitBlk2(t.login)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	for mod, data := range t.modules {
		idx, _, _, err := loginModule(blocks, mod)
		if err != nil || idx < 0 {
			return nil, http.StatusInternalServerError, fmt.Errorf("reward module %d unavailable", mod)
		}
		blocks, err = setLoginModule(blocks, idx, mod, data)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	updated := rebuildBlk2(top, blocks)
	if len(t.outfits) > 0 {
		updated, _, err = ensureOutfitInstances(updated, t.outfits, t.now)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	if synced, _, changed := s.syncErosAfterGrantLocked(updated); changed {
		updated = synced
	}
	if len(loginModuleBlock(s.loginBody, 6)) > 0 {
		updated, err = syncAllPoolBalances(updated)
		if err == nil {
			updated, err = s.refreshGachaAffordable(updated)
		}
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}
	_, blocks, err = splitBlk2(updated)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	if findInventoryBlock(blocks) < 0 {
		return nil, http.StatusInternalServerError, errors.New("inventory module missing")
	}
	var group, delta []byte
	for _, rec := range t.records {
		group = pbwire.AppendBytes(group, 1, rec)
	}
	if len(group) != 0 {
		delta = pbwire.AppendBytes(nil, 1, pbwire.AppendBytes(nil, 4, group))
	}
	delta = appendModuleDelta(delta, blocks, 3)
	for _, mod := range []int{2, 11, dailyCampaignModule} {
		if _, ok := t.modules[mod]; ok {
			delta = appendModuleDelta(delta, blocks, mod)
		}
	}
	for _, mod := range []int{5, 6, 7, 8, erosModuleNumber, erosSpotlightModuleNumber, passModule, outfitsModuleNumber, eventRewindModuleNumber, 10, 17, growthFundModule} {
		if !bytes.Equal(loginModuleBlock(s.loginBody, mod), loginModuleBlock(updated, mod)) {
			delta = appendModuleDelta(delta, blocks, mod)
		}
	}
	if err := s.writeLoginStateLocked(updated); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	s.rev = max(s.rev, nonce)
	delta = pbwire.AppendUvarint(delta, 4, s.nextRevLocked())
	return pbwire.AppendUvarint(delta, 5, 1), http.StatusOK, nil
}
