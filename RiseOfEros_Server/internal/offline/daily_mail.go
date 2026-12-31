package offline

import (
	"errors"
	"fmt"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

const dailyOfflineMailPrefix = "daily_offline"

// dailyOfflineMailItems：神之玉×10000、梦之晶×10000、通行证代币×100。
func dailyOfflineMailItems() []MailItem {
	return []MailItem{
		{ID: "diamond", Type: "Diamond", Count: 10000},
		{ID: "gem", Type: "Gem", Count: 10000},
		{ID: "pass_accessory_token", Type: "AccessoryToken", Count: 100},
	}
}

// hasMailUniqueKey reports whether the mailbox already contains a mail with
// the given #15 unique key.
func hasMailUniqueKey(login []byte, key string) (bool, error) {
	_, blk2, err := splitBlk2(login)
	if err != nil {
		return false, err
	}
	idx := findMailBlock(blk2)
	if idx < 0 {
		return false, errors.New("mail block not found")
	}
	fs, err := blockFields(blk2, idx)
	if err != nil {
		return false, err
	}
	for _, f := range fs {
		if f.Num != 10 || f.Wire != 2 {
			continue
		}
		entries, derr := pbwire.Decode(f.Data)
		if derr != nil {
			return false, derr
		}
		for _, entry := range entries {
			if entry.Num != 1 || entry.Wire != 2 {
				continue
			}
			fields, ferr := pbwire.Decode(entry.Data)
			if ferr != nil {
				continue
			}
			for _, mf := range fields {
				if mf.Num == 15 && mf.Wire == 2 && string(mf.Data) == key {
					return true, nil
				}
			}
		}
		break
	}
	return false, nil
}

// ensureDailyOfflineMail adds one daily supply mail per local calendar day.
// It is idempotent: the mail key embeds the date and account UID.
func ensureDailyOfflineMail(login []byte, now time.Time) ([]byte, bool, error) {
	if len(login) == 0 {
		return login, false, nil
	}
	date := now.Format("2006-01-02")
	key := dailyOfflineMailPrefix + ":" + date + ":" + templateUID(login)
	exists, err := hasMailUniqueKey(login, key)
	if err != nil {
		return login, false, err
	}
	if exists {
		return login, false, nil
	}
	title := "每日离线补给 · " + date
	body := "每日离线补给：神之玉×10000、梦之晶×10000、通行证代币×100。"
	updated, _, err := addMailWithMeta(login, nil, title, body, dailyOfflineMailItems(), 30, key, "system:offline-daily")
	if err != nil {
		return login, false, fmt.Errorf("add daily offline mail: %w", err)
	}
	return updated, true, nil
}
