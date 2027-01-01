package offline

import (
	"bytes"
	"compress/gzip"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/eros-offline/riseofeseros/internal/pbwire"
)

// Use the template's profile ID for local metadata, not the account directory name.
func templateUID(login []byte) string {
	profile := gachaBytes(loginModuleBlock(login, 2), 2)
	id := protoStringField(profile, 1)
	if len(id) == 26 && id == protoStringField(profile, 2) && id == protoStringField(profile, 3) {
		return id
	}
	return "OFFLINEPLAYERAAAAAAAAAAAAA"
}

// Server 是离线回放面：把抓包得到的原版响应按路径重放，并持久化玩家存档。
type Server struct {
	log      *slog.Logger
	stateDir string

	mu           sync.Mutex
	storageState []byte                  // 合并后的玩家存储（storage 消息：repeated key/value）
	cleared      bool                    // 是否已提交过 1-1 战斗结果（PATCH /stage/{id}）
	cleared103   bool                    // E28: 收到符合已观察形态的 1-3 结算请求
	cleared102   bool                    // 是否已提交过 1-2 战斗结果（PATCH /stage/MainStageEasy0102）
	signedIn     bool                    // 是否已调用过 /sign_in/sign（E26）
	dailyMailOn  bool                    // New() 初始化后启用每日离线邮件（bare Server 测试保持原快照不变）
	guideStep    int                     // 1: artifact, 2: suit, 3: team persisted
	gachaCount   int                     // /gacha/play 调用次数（决定回放第几发的响应）
	gachaModes   map[string]gachaMode    // GM 卡池模式覆盖（pool id 或 "*"；state/gacha_modes.json）
	stageStars   map[string]int          // stageId → 已结算星数（进度，落 progress.json.stages）
	stageRewards map[string]*stageReward // /login 顶层 #3 关卡奖励表（客户端「固定奖励」面板同源）
	vipLevels    []VipLevelRow           // SETTINGS VipLevels（VIP 经验→等级，vip_levels.csv；未加载用内置阈值）

	equipment        map[string]*EquipmentRow          // 装备静态表（equipment.csv）
	equipmentStats   map[string]*equipmentStatRow      // 装备词条区间（equipment_stat.csv）
	equipmentSubPool map[string][]equipmentStatWeight  // 副词条池（equipment_stat_pool.csv）
	equipmentSetPool map[string][]equipmentSetWeight   // 套装池 → 套装 Id（equipment_set_pool.csv）
	equipmentSetIDs  map[string]bool                   // 合法套装 Id（equipment_set.csv）
	divineBond       map[string]map[int]divineBondNode // 内置神绊节点、费用与前置条件
	eros             *erosRules                        // 蜜室礼物、角色适配、胶片与解锁经验静态表
	eventRewinds     *eventRewindRules                 // 往事回忆（Event Rewind）活动/章节/关卡与全清奖励静态表
	erosPlayBody     []byte                            // POST /eros/play 官方完整 delta 模板（seq28）
	rev              uint64                            // 合成/改写 delta 响应尾部的修订号（field4），必须高于客户端当前值

	loginBody              []byte            // 已把 #1 字段替换为本地签发 jwt 的 /login 响应
	guestLoginBody         []byte            // 删除全部账户后回退到游客状态所用的回放 /login 快照
	battleStatusBody       []byte            // GET /battle_status 响应（空 protobuf）
	stageBody              []byte            // POST /stage 响应（关卡令牌，默认/回退）
	stageUpdateBody        []byte            // PATCH /stage/{id} 响应（战斗数据，默认/回退）
	teamSetBody            []byte            // POST /team/set 响应
	teamSetEasy0102Body    []byte            // POST /team/set 响应（1-2 教学进度）
	stageStartByID         map[string][]byte // stageId → POST /stage 响应
	stageUpdateByID        map[string][]byte // stageId → PATCH /stage/{id} 响应
	partialBody            []byte            // GET /player/partial 响应（按 proj 的投影数据）
	partialAfterBody       []byte            // GET /player/partial 响应：1-1 通关后的投影数据（E22）
	partialAfterGachaBody  []byte            // GET /player/partial 响应：抽卡后的投影数据（E23）
	partialAfterGacha2Body []byte            // GET /player/partial 响应：1-2/ Avg01B 通关后的投影数据（E23）
	postGachaStorage       []byte            // 抽卡后客户端应写回的 storage 块（含 TUTORIAL 的 "1-2" 标记）
	gachaPlayBody          []byte            // POST /gacha/play 第 1 发响应（E23）
	gachaPlay2Body         []byte            // POST /gacha/play 第 2 发响应（E23）
	gachaProbBody          []byte            // GET /gacha/probability/* 响应（E23）
	playerCountsBody       []byte            // POST /player/counts 响应（E23）
	missionRewardBody      []byte            // POST /player/mission/reward 响应（E23）
	partialSignInBody      []byte            // GET /player/partial?proj=sign_ins 响应（未签到，E26）
	partialSignInAfterBody []byte            // GET /player/partial?proj=sign_ins 响应（已签到，E26）
	localPackEntry         []byte            // optional local Shop_PPack overlay (not persisted)
	partialShopsBody       []byte            // GET /player/partial?proj=shops 响应（E26）
	shopsVipBody           []byte            // partialShopsBody 按 VIP 等级重算 criteriaFulfill 的缓存
	shopsVipLevel          uint64            // shopsVipBody 对应的 VIP 等级
	signInBody             []byte            // POST /sign_in/sign 响应（E26）
	storageBody            []byte
	timeBody               []byte
	infoJSON               []byte
	globalJSON             []byte
	sdkLoginJSON           []byte
	sdkPlayerJSON          []byte
	offlineAccount         *offlineAccountState
	offlineAccounts        map[string]offlineAccountState
	offlineStateRoot       string
	offlinePrimaryID       string
	offlineStarterLogin    []byte
	offlineMailTemplate    []byte
	productsJSON           []byte
	newsJSON               []byte
	items                  []ItemRow         // GM 物品表（data/tables/items.csv）
	exchange               []ExchangeRow     // 货币兑换表（data/tables/item_exchange.csv）
	playerLevels           []PlayerLevelRow  // 玩家等级表（data/tables/player_levels.csv）
	stageExp               map[string]uint64 // 关卡通关经验（data/tables/stage_exp.csv）
	giftboxes              map[string]giftboxDefinition
	suitTotals             []uint64          // 战装等级累计经验阈值（battle_suit_exp_to_level.csv）
	suitItemExp            map[string]uint64 // 战装经验道具 → 经验（battle_suit_exp_items.csv）
}

// New 从 dataDir/replay 载入回放数据。
func New(dataDir string, log *slog.Logger) (*Server, error) {
	stateDir := filepath.Join(dataDir, "state")
	s := &Server{log: log, stateDir: stateDir, offlineStateRoot: stateDir}
	var err error
	s.divineBond, err = loadDivineBondNodes()
	if err != nil {
		return nil, fmt.Errorf("load divine bond tables: %w", err)
	}
	if s.log != nil {
		s.log.Info("divine bond tables loaded", "suits", len(s.divineBond))
	}
	s.giftboxes, err = loadGiftboxes()
	if err != nil {
		return nil, fmt.Errorf("load giftbox table: %w", err)
	}
	if s.log != nil {
		s.log.Info("giftbox table loaded", "giftboxes", len(s.giftboxes))
	}
	s.eros, err = loadErosRules()
	if err != nil {
		return nil, fmt.Errorf("load Eros tables: %w", err)
	}
	if s.log != nil {
		s.log.Info("Eros tables loaded", "films", len(s.eros.films), "characters", len(s.eros.gifts))
	}
	s.eventRewinds, err = loadEventRewindRules()
	if err != nil {
		return nil, fmt.Errorf("load event rewind table: %w", err)
	}
	if s.log != nil {
		s.log.Info("event rewind tables loaded", "events", len(s.eventRewinds.events))
	}
	replay := filepath.Join(dataDir, "replay")
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(replay, name))
		if err != nil {
			return nil
		}
		return b
	}
	s.loginBody = read("login.proto")
	s.guestLoginBody = s.loginBody
	s.battleStatusBody = read("battle_status.proto")
	s.stageBody = read("stage_start.proto")
	s.stageUpdateBody = read("stage_avg01a.proto")
	s.teamSetBody = read("team_set.proto")
	s.teamSetEasy0102Body = read("team_set_easy0102.proto")
	s.stageStartByID = map[string][]byte{
		firstStoryID:        s.stageBody,
		"MainStageEasy0101": read("stage_start_easy0101.proto"),
		"MainStageEasy0102": read("stage_start_easy0102.proto"),
		"MainStageAvg01B":   read("stage_start_avg01b.proto"),
	}
	s.stageUpdateByID = map[string][]byte{
		firstStoryID:        s.stageUpdateBody,
		"MainStageEasy0101": read("stage_easy0101.proto"),
		"MainStageEasy0102": read("stage_easy0102.proto"),
		"MainStageAvg01B":   read("stage_avg01b.proto"),
	}
	s.partialBody = read("player_partial.proto")
	s.partialAfterBody = read("player_partial_after.proto")
	s.partialAfterGachaBody = read("player_partial_after_gacha29.proto")
	s.partialAfterGacha2Body = read("player_partial_after_gacha2.proto")
	s.postGachaStorage = read("storage_gacha_entry.proto")
	s.gachaPlayBody = read("gacha_play.proto")
	s.gachaPlay2Body = read("gacha_play2.proto")
	s.gachaProbBody = read("gacha_probability_resident.proto")
	s.playerCountsBody = read("player_counts.proto")
	s.missionRewardBody = read("mission_reward.proto")
	s.erosPlayBody, err = loadErosPlayTemplate(filepath.Join(replay, "character_eros_play.proto"))
	if err != nil {
		return nil, fmt.Errorf("load Eros play template: %w", err)
	}
	s.partialSignInBody = read("player_partial_sign_in.proto")
	s.partialSignInAfterBody = read("player_partial_sign_in_after.proto")
	s.partialShopsBody = read("player_partial_shops.proto")
	voucherPages, err := loadLocalVoucherPages()
	if err != nil {
		return nil, fmt.Errorf("load local voucher table: %w", err)
	}
	s.partialShopsBody = appendLocalVoucherPages(s.partialShopsBody, voucherPages)
	s.partialShopsBody = appendSelectTicketCommodities(s.partialShopsBody)
	if err := s.configureOfflinePacks(filepath.Join(dataDir, "offline_packs.csv")); err != nil {
		return nil, fmt.Errorf("offline packs: %w", err)
	}
	// 0.1.1：ECoin 退市，商店里 ECoin 计价的商品统一改为梦之晶（gem）购买。
	s.partialShopsBody = convertEcoinShopSnapshot(s.partialShopsBody)
	s.partialShopsBody = appendOutfitShopExtra(s.partialShopsBody)
	s.partialShopsBody = appendEventRewindShopExtra(s.partialShopsBody)
	s.signInBody = read("sign_in.proto")
	s.storageBody = read("storage.proto")
	s.timeBody = read("time.proto")
	s.infoJSON = read("info.json")
	s.globalJSON = read("global_storage.json")
	s.sdkLoginJSON = read("sdk_login.json")
	s.sdkPlayerJSON = read("sdk_player.json")
	s.offlineStarterLogin = read("login_initial.proto")
	s.offlineMailTemplate = replayMailTemplate(s.loginBody)
	if err := s.loadOfflineAccountLocked(); err != nil {
		return nil, fmt.Errorf("load offline account: %w", err)
	}
	s.productsJSON = read("products.json")
	s.newsJSON = read("news.json")
	if len(s.loginBody) == 0 {
		return nil, fmt.Errorf("replay data missing: %s", filepath.Join(replay, "login.proto"))
	}
	if b, err := os.ReadFile(filepath.Join(s.stateDir, "storage.proto")); err == nil && len(b) > 0 {
		s.storageState = b
	}
	if migrated, changed := completeBlockedErosTutorial(s.storageState); changed {
		path := filepath.Join(s.stateDir, "storage.proto")
		if err := writeAtomicFile(s.stateDir, path, migrated); err != nil {
			return nil, fmt.Errorf("persist Eros tutorial skip flag: %w", err)
		}
		s.storageState = migrated
		if s.log != nil {
			s.log.Info("skipped incomplete Eros tutorial", "flag", "ErosmenututorialFin_Finish")
		}
	}
	s.loadProgress()
	s.loadGachaModesLocked()
	replayLogin := s.loginBody
	s.loginBody = s.prepareLoginSnapshot(replayLogin, s.usesFreshStart())
	s.guestLoginBody = bytes.Clone(s.loginBody)
	s.dailyMailOn = true
	if b, err := os.ReadFile(filepath.Join(s.stateDir, "login.proto")); err == nil && len(b) > 0 {
		s.loginBody = s.prepareLoginSnapshot(b, s.usesFreshStart())
		mailSource := replayLogin
		if s.usesFreshStart() {
			mailSource = nil // Never import captured mail into a fresh account.
		}
		if s.offlineAccount != nil {
			s.loginBody, err = applyOfflineNickname(s.loginBody, s.offlineAccount.Nickname)
			if err != nil {
				return nil, fmt.Errorf("load offline nickname: %w", err)
			}
		}
		if repaired, changed, rerr := ensureMailModule(s.loginBody, mailSource); rerr != nil {
			return nil, fmt.Errorf("restore mail module: %w", rerr)
		} else if changed {
			s.loginBody = repaired
			if s.log != nil {
				s.log.Info("mail module restored from replay")
			}
		}
		if synced, changed, serr := s.syncErosUnlocks(s.loginBody); serr != nil {
			return nil, fmt.Errorf("normalize Eros state: %w", serr)
		} else if changed {
			s.loginBody = synced
		}
		recovered, moved, rerr := recoverPassExperience(s.loginBody)
		if rerr != nil {
			return nil, fmt.Errorf("recover pass experience: %w", rerr)
		}
		s.loginBody = recovered
		if !bytes.Equal(b, s.loginBody) {
			if err := s.writeLoginStateLocked(s.loginBody); err != nil {
				return nil, fmt.Errorf("persist login state normalization: %w", err)
			}
		}
		if moved != 0 {
			s.log.Info("recovered pass experience", "event", passEvent026, "experience", moved)
		}
	} else if s.usesFreshStart() {
		if err == nil {
			err = errors.New("empty login.proto")
		}
		return nil, fmt.Errorf("load active offline profile: %w", err)
	}
	if err := s.initToken(); err != nil {
		return nil, err
	}
	if rewards, err := parseStageRewards(s.loginBody); err != nil {
		if s.log != nil {
			s.log.Warn("stage reward table parse failed", "err", err)
		}
	} else {
		s.stageRewards = rewards
		if s.log != nil {
			s.log.Info("stage reward table loaded", "stages", len(rewards))
		}
	}
	return s, nil
}

func loadErosPlayTemplate(path string) ([]byte, error) {
	if body, err := os.ReadFile(path); err == nil && len(body) > 0 {
		return body, nil
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	reader, err := gzip.NewReader(bytes.NewReader(embeddedErosPlayGZIP))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

func (s *Server) prepareLoginSnapshot(body []byte, fresh bool) []byte {
	if synced, err := syncAllPoolBalances(body); err != nil {
		if s.log != nil {
			s.log.Warn("gacha pool balance sync failed", "err", err)
		}
	} else if !bytes.Equal(synced, body) {
		body = synced
	}
	if refreshed, err := s.refreshGachaAffordable(body); err != nil {
		if s.log != nil {
			s.log.Warn("gacha affordable refresh failed", "err", err)
		}
	} else if !bytes.Equal(refreshed, body) {
		body = refreshed
	}
	// 开局 VIP：档案模块 #12 = LevelExp{1: level, 2: exp}；低于目标时抬到 VIP 17 / 624950 经验并落盘。
	// 新档（fresh）同样套用满级 VIP 17（YG 2026-12-30 反馈：新号 VIP 没内置到满级）。
	if vip, changed := applyStartVip(body); changed {
		body = vip
		lv, exp := ProfileVip(vip)
		if s.log != nil {
			s.log.Info("start vip applied", "level", lv, "exp", exp)
		}
	}
	// 角色卡池补齐全部可玩角色战装（7 个角色池；神器/配件池不动）。
	if expanded, changed, err := applyFullCharacterPools(body); err != nil {
		if s.log != nil {
			s.log.Warn("gacha full character roster failed", "err", err)
		}
	} else if changed {
		body = expanded
		if s.log != nil {
			s.log.Info("gacha character pools expanded to full roster")
		}
	}
	// 全部卡池（模块 6 + 模块 34 配件池）开放时间改为常驻。
	if scheduled, changed, err := applyPermanentPoolTimes(body); err != nil {
		if s.log != nil {
			s.log.Warn("gacha permanent pool times failed", "err", err)
		}
	} else if changed {
		body = scheduled
		if s.log != nil {
			s.log.Info("gacha pool times normalized to permanent")
		}
	}
	// 精选/自选池补齐默认 WISH 选择，进入卡池即可直接抽（仍可在 WISH 弹窗改选）。
	if selected, changed, err := applyDefaultGachaSelections(body); err != nil {
		if s.log != nil {
			s.log.Warn("gacha default selections failed", "err", err)
		}
	} else if changed {
		body = selected
		if s.log != nil {
			s.log.Info("gacha default selections applied")
		}
	}
	// 活动任务与签到活动结束时间改为常驻，客户端不再显示限时/下架。
	if normalized, changed, err := applyPermanentActivityTimes(body); err != nil {
		if s.log != nil {
			s.log.Warn("activity permanent times failed", "err", err)
		}
	} else if changed {
		body = normalized
		if s.log != nil {
			s.log.Info("activity times normalized to permanent")
		}
	}
	// 商店页与商品时限统一永久化（常驻写法 {10800, 2019697200}），去掉限时下架倒计时。
	if permanent := applyPermanentShopLoginTimes(body); !bytes.Equal(permanent, body) {
		body = permanent
		if s.log != nil {
			s.log.Info("shop times normalized to permanent")
		}
	}
	// 历史 GM 邮件附件类型归一（如 Offense → BattleSuit），否则客户端图标显示 ???、领取落错模块。
	if normalized, changed, err := normalizeMailAttachmentKinds(body); err != nil {
		if s.log != nil {
			s.log.Warn("mail attachment kind normalization failed", "err", err)
		}
	} else if changed {
		body = normalized
		if s.log != nil {
			s.log.Info("mail attachment kinds normalized")
		}
	}
	return body
}

// initToken 用抓到的 SDK access_token 现签一个外层 HS256 jwt，并写进 /login 响应的 #1 字段。
func (s *Server) initToken() error {
	var sl struct {
		AccessToken string `json:"access_token"`
	}
	if len(s.sdkLoginJSON) > 0 {
		_ = json.Unmarshal(s.sdkLoginJSON, &sl)
	}
	jti := make([]byte, 64)
	if _, err := rand.Read(jti); err != nil {
		return err
	}
	uid := templateUID(s.loginBody)
	payload, _ := json.Marshal(map[string]string{
		"aud": uid,
		"jti": base64.StdEncoding.EncodeToString(jti),
		"xpt": sl.AccessToken,
	})
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) +
		"." + base64.RawURLEncoding.EncodeToString(payload)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(unsigned))
	token := unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	if nb, ok := pbwire.ReplaceBytes(s.loginBody, 1, []byte("jwt:"+token)); ok {
		s.loginBody = nb
	} else {
		s.log.Warn("login.proto 未找到 #1 字段，沿用原始 token")
	}
	s.log.Info("offline token issued", "uid", uid, "has_sdk_token", sl.AccessToken != "")
	return nil
}

// Handler 返回离线回放面的路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.syncFirstChapterLocked()
		// 1-1 教学队伍回放会引用 suit_Kart_1；客户端在 /login 时就把模块 5
		// 载入本地，若等 /team/set 才补发，客户端构造战斗波次仍会 KeyNotFound。
		if s.usesFreshStart() && !s.cleared102 {
			if err := s.ensureTutorialAwardLocked(5, s.gachaPlay2Body, "suit_Kart_1"); err != nil {
				s.log.Warn("tutorial kart suit seed failed", "err", err)
			}
		}
		step := s.guideStep
		if err := s.syncGuideDrawsLocked(s.cleared102); err != nil {
			s.log.Warn("tutorial awards sync failed", "err", err)
		} else if step != s.guideStep {
			s.saveProgressLocked()
		}
		// 蜜室状态必须先归一化并落盘，再做章节投影；否则下一次赠礼/播放
		// 会从旧 loginBody 重新生成模块 22，把人物解锁和胶片前置条件回退。
		if synced, changed, err := s.syncErosUnlocks(s.loginBody); err == nil && changed {
			if err := s.writeLoginStateLocked(synced); err == nil {
				s.loginBody = synced
			}
		}
		// 每个本地自然日发放一封离线补给邮件（神之玉/梦之晶/通行证代币），按日期键幂等。
		if s.dailyMailOn {
			if mailed, changed, err := ensureDailyOfflineMail(s.loginBody, time.Now()); err != nil {
				s.log.Warn("daily offline mail failed", "err", err)
			} else if changed {
				if werr := s.writeLoginStateLocked(mailed); werr != nil {
					s.log.Warn("daily offline mail persist failed", "err", werr)
				} else {
					s.loginBody = mailed
					s.log.Info("daily offline mail granted", "date", time.Now().Format("2006-01-02"))
				}
			}
		}
		// 生效中的月卡每天补发一封权益邮件（按 月卡+日期+UID 幂等），离线端不依赖在线发奖服务。
		if mailed, changed, err := ensureMonthlyCardMails(s.loginBody, time.Now()); err != nil {
			s.log.Warn("monthly card daily mail failed", "err", err)
		} else if changed {
			if werr := s.writeLoginStateLocked(mailed); werr != nil {
				s.log.Warn("monthly card daily mail persist failed", "err", werr)
			} else {
				s.loginBody = mailed
				s.log.Info("monthly card daily mail granted", "date", time.Now().Format("2006-01-02"))
			}
		}
		body := s.loginBody
		ids := s.clearedStageIDsLocked()
		projected := projectLoginStageIDs(body, ids...)
		s.mu.Unlock()
		writeProto(w, s.projectLoginPacks(projected))
	})
	mux.HandleFunc("/player/storage", s.handleStorage)
	mux.HandleFunc("/time", func(w http.ResponseWriter, r *http.Request) {
		// 0.1.1：每日签到/补签与活动倒计时需要真实当前时间；抓包静态时间冻结会导致跨日不刷新。
		writeJSON(w, []byte(fmt.Sprintf(`{"timestamp":%d}`, time.Now().Unix())))
	})
	mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
		// 把 time 字段换成当前时间。
		var m map[string]any
		if json.Unmarshal(s.infoJSON, &m) == nil {
			m["time"] = time.Now().Unix()
			if b, err := json.Marshal(m); err == nil {
				writeJSON(w, b)
				return
			}
		}
		writeJSON(w, s.infoJSON)
	})
	mux.HandleFunc("/v1/heros-game/news", func(w http.ResponseWriter, r *http.Request) {
		// 原版公告/新闻接口（api-sermo.pinkcore.net），离线用最近 8 条快照回放，避免真网 1.18MB 拉取+解析造成转圈。
		if len(s.newsJSON) == 0 {
			writeJSON(w, []byte("[]"))
			return
		}
		writeJSON(w, s.newsJSON)
	})
	mux.HandleFunc("/global_storage", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.globalJSON)
	})
	mux.HandleFunc("/service/token", func(w http.ResponseWriter, r *http.Request) {
		// 断网/已有登录模型时 PassKit 会刷新服务令牌；原先落到根路由空 200，
		// 客户端拿不到 TokenResult 会在 ToPassKitLoginResult 触发 NullReferenceException。
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		s.log.Info("service token request", "method", r.Method, "req_bytes", len(body))
		writeJSON(w, s.sdkLoginJSON)
	})
	mux.HandleFunc("/account/v2/erolabs/login", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.sdkLoginJSON)
	})
	mux.HandleFunc("/player", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		body := append([]byte(nil), s.sdkPlayerJSON...)
		s.mu.Unlock()
		writeJSON(w, body)
	})
	mux.HandleFunc("/purchase/v3/products_by_language", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.productsJSON)
	})
	// SDK 支付：未完成订单查询（E27）。此前兜底空响应，客户端 JSON 解析空引用直接崩（商店 NullReferenceException）。
	mux.HandleFunc("/purchase/v3/erolabs/orders/unfinished", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []byte(`{"order_ids":[]}`))
	})
	// 新手教程关卡链（E19）。
	mux.HandleFunc("/battle_status", func(w http.ResponseWriter, r *http.Request) {
		writeProto(w, s.battleStatusBody)
	})
	mux.HandleFunc("/stage", func(w http.ResponseWriter, r *http.Request) {
		// 请求体 #3 是 stageId（如 MainStageEasy0101），按它选回放响应（E19/E21）。
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		id := protoStringField(body, 3)
		if b, ok := s.stageStartByID[id]; ok && len(b) > 0 {
			writeProto(w, b)
			return
		}
		// 其余关卡按请求的 stageId/章节动态构造启动响应（旧版写死 stage_start.proto 的
		// MainStageAvg01A，请求 2-x 时客户端拿到错 stageId 会一直转圈后报网络错误）。
		if b := s.buildStageStart(body, id); len(b) > 0 {
			writeProto(w, b)
			return
		}
		writeProto(w, s.stageBody)
	})
	// 关卡结算（E28/E29）：通关时按 /login 顶层 #3 关卡奖励表真实发奖并写回战役进度；其余形态沿用回放。
	mux.HandleFunc("/stage/", s.handleStageResult)
	// 扫荡（E29）：已通关关卡按掉落表发 times 次固定掉落。
	mux.HandleFunc("/stage_skip", s.handleStageSkip)
	// 编队设置：教学阶段回放抓包，通关 1-2 之后真实写回模块 4（见 team.go）。
	mux.HandleFunc("/team/set", s.handleTeamSet)
	// 断空塔配队/排行榜（见 tower.go）：模块 23 TowerTeams 与常驻排行榜骨架。
	mux.HandleFunc("/tower_team/set", s.handleTowerTeamSet)
	mux.HandleFunc("/tower/leaderboard", s.handleTowerLeaderboard)
	// 抽卡（E23）：按调用次数回放第 1/2 发结果；抽卡成功即把教学状态推进到 1-2（线上由客户端 PUT 写回）。
	// 抽卡（E23/E27）：通用、指定卡池（/gacha/play/{pool}）与配件召唤（/gacha_accessory/play/{pool}）走同一套回放。
	mux.HandleFunc("/gacha/play", s.handleGachaPlay)
	mux.HandleFunc("/gacha/play/", s.handleGachaPlay)
	mux.HandleFunc("/gacha_accessory/play/", s.handleGachaPlay)
	mux.HandleFunc("/gacha_accessory/clear_reward/", s.handleGachaAccessoryClearReward)
	mux.HandleFunc("/gacha_accessory/reward/", s.handleGachaAccessoryClearReward)
	mux.HandleFunc("/gacha_accessory/", s.handleGachaAccessoryFallback)
	// 自选 UP 卡池保存选择（E28）：写回池 #15.#2 CurrentSelections 并回模块 6 增量（见 gacha.go）。
	mux.HandleFunc("/gacha/select", s.handleGachaSelect)
	mux.HandleFunc("/gacha/reward", s.handleGachaReward)
	// 商店购买（E31）：凭证兑换箱等走 POST /shop/buy，按 /player/partial?proj=shops 的页内商品扣费发奖。
	mux.HandleFunc("/shop/buy", s.handleShopBuy)
	// 成长基金购买走 /shop/buy（模块 51 解锁），奖励领取走 POST /player/growth_fund/reward。
	mux.HandleFunc("/player/growth_fund/reward", s.progressHandler(s.stageGrowthFundReward))
	// 月卡购买在 /shop/buy 写模块 17 并补发每日邮件；手动领取走 POST /monthly_card/collect/{id}。
	mux.HandleFunc("/monthly_card/collect/", s.handleMonthlyCardCollect)
	mux.HandleFunc("/main_campaign/redeem_star", s.progressHandler(s.redeemMainStarsLocked))
	mux.HandleFunc("/player/equipment/{uid}/upgrade", s.progressHandler(s.upgradeEquipmentLocked))
	mux.HandleFunc("/player/eros_spotlight/rooms/unlock", s.progressHandler(s.unlockErosSpotlightRoomLocked))
	mux.HandleFunc("/player/pass/reward", s.handlePassReward)
	mux.HandleFunc("/v1/giftbox/redeem/", s.handleGiftboxRedeem)
	// 货币兑换（ItemExchange 表，如 神之玉→梦之晶）：POST /player/exchange。
	mux.HandleFunc("/player/exchange", s.handlePlayerExchange)
	// 神器/装备批量出售（ItemExchangeRequests）：POST /player/exchanges。
	mux.HandleFunc("/player/exchanges", s.progressHandler(s.stagePlayerExchanges))
	// 邮箱领取：POST /player/mailbox/redeem（repeated #1 = 邮件 id 列表）。
	mux.HandleFunc("/player/mailbox/redeem", s.handleMailboxRedeem)
	// 邮箱删除已读：DELETE /player/mailbox（删除 #9 read=1 或 #8 itemGiven=1 的邮件）。
	mux.HandleFunc("/player/mailbox", s.handleMailboxDelete)
	mux.HandleFunc("/player/battle_suit/", s.handleBattleSuit)
	mux.HandleFunc("/gacha/probability/", func(w http.ResponseWriter, r *http.Request) {
		writeProto(w, s.gachaProbBody)
	})
	// 玩家计数/任务奖励（E23）。
	mux.HandleFunc("/player/counts", func(w http.ResponseWriter, r *http.Request) {
		writeProto(w, s.projectReplayNickname(s.playerCountsBody))
	})
	mux.HandleFunc("/player/mission/reward", s.handleMissionReward)
	mux.HandleFunc("/player/achieve_mission/reward", s.handleAchievementReward)
	// 大厅进入章节时的投影数据（E20）；按教学进度返回通关态投影（E22/E23），避免教程循环。
	// E26：按 proj 参数分派签到/商店投影，避免客户端拿章节投影解析失败而长转圈。
	mux.HandleFunc("/player/partial", func(w http.ResponseWriter, r *http.Request) {
		// partial 响应与写操作一样携带全局修订号：客户端请求头 Nonce 是它当前已见修订号，
		// 服务端必须回一个更大的 #4（并置 #5 IsSync=1），否则商店等投影会被客户端判定过期并反复重拉。
		nonce, err := purchaseNonce(r)
		if err != nil {
			http.Error(w, "invalid partial nonce", http.StatusBadRequest)
			return
		}
		writePartial := func(body []byte) {
			if len(body) == 0 {
				writeProto(w, body)
				return
			}
			s.mu.Lock()
			if nonce > s.rev {
				s.rev = nonce
			}
			stamped := stampDeltaWithRev(body, s.nextRevLocked())
			s.mu.Unlock()
			writeProto(w, stamped)
		}
		for _, proj := range r.URL.Query()["proj"] {
			switch proj {
			case "mailbox":
				s.mu.Lock()
				body, err := projectMailboxPartial(s.partialBody, s.loginBody)
				s.mu.Unlock()
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				writePartial(body)
				return
			case "sign_ins":
				s.mu.Lock()
				login := s.loginBody
				basePartial := s.partialSignInBody
				if len(basePartial) == 0 {
					basePartial = s.partialSignInAfterBody
				}
				if len(loginModuleBlock(login, signInModule)) > 0 && len(basePartial) > 0 {
					body, err := projectSignInPartial(basePartial, login, time.Now())
					s.mu.Unlock()
					if err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					writePartial(body)
					return
				}
				s.mu.Unlock()
				var body []byte
				if s.isSignedIn() && len(s.partialSignInAfterBody) > 0 {
					body = s.partialSignInAfterBody
				} else if len(s.partialSignInBody) > 0 {
					body = s.partialSignInBody
				} else {
					body = s.partialAfterGacha2Body
				}
				writePartial(body)
				return
			case "shops":
				if len(s.partialShopsBody) > 0 {
					s.mu.Lock()
					body := s.shopsBodyLocked()
					s.mu.Unlock()
					writePartial(body)
					return
				}
			}
		}
		flags := s.tutorialFlags()
		s.mu.Lock()
		cleared, cleared102 := s.cleared, s.cleared102
		tutorial := s.usesFreshStart() && !s.cleared103
		login := s.loginBody
		ids := s.clearedStageIDsLocked()
		s.mu.Unlock()
		body := s.partialBody
		switch {
		case strings.Contains(flags, "1-2") && cleared102 && len(s.partialAfterGacha2Body) > 0:
			body = s.partialAfterGacha2Body
		case strings.Contains(flags, "1-2") && len(s.partialAfterGachaBody) > 0:
			body = s.partialAfterGachaBody
		case cleared || strings.Contains(flags, "GachaOnce"):
			body = s.partialAfterBody
		}
		// 回放的章节底图已通关 1-1 甚至剧情 B，不能靠叠加进度撤销。
		if tutorial {
			body = replaceDeltaModule(body, 11, loginModuleBlock(login, 11))
		}
		if len(ids) > 0 {
			body, _ = projectCampaignClears(body, ids...)
		}
		writePartial(projectDailyCampaign(projectClaimedStars(body, login), login))
	})
	// 蜜室礼物使用与胶片播放（E25）：按实际香水数量更新当前模块 3/22，不合入旧回放模块。
	mux.HandleFunc("/player/character/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/eros/unlock"):
			s.handleErosUnlock(w, r, p)
		case strings.HasSuffix(p, "/eros/play"):
			body, err := s.erosPlayDelta(p)
			if err != nil {
				writeErr(w, err)
				return
			}
			s.log.Info("character eros play", "path", p, "len", len(body))
			writeProto(w, body)
		case strings.HasSuffix(p, "/eros/check"):
			// 在线抓包 seq27：200 + 空 body。
			writeProto(w, nil)
		default:
			// 其余蜜室/角色接口暂无抓包，先回最近一份玩家快照（任务领奖 seq45）。
			body := s.missionRewardBody
			if len(body) == 0 {
				body = s.gachaPlay2Body
			}
			body = s.projectReplayNickname(body)
			s.log.Info("character fallback", "path", p, "len", len(body))
			writeProto(w, body)
		}
	})
	// 每日签到（E26）：回放在线 seq33 的奖励增量，并把模块并入 /login 快照落盘，
	// 之后 /player/partial?proj=sign_ins 返回已签到版投影。
	mux.HandleFunc("/sign_in/sign", s.handleSignIn)
	mux.HandleFunc("/sign_in/resign", s.handleSignInResign)
	// 门户（Erolabs 登录页）最小占位。
	mux.HandleFunc(sdkWalletPath, s.handleSDKWallet)
	// Erolabs SDK 初始化/换 token 的本地模拟（离线无外网时 SDK 会报 Init_InvalidConfig）。
	mux.HandleFunc(sdkConfigPath, s.handleSDKConfig)
	mux.HandleFunc(sdkCheckLoginPath, s.handleSDKCheckLoginURL)
	mux.HandleFunc(sdkTokenAccess, s.handleSDKTokenAccess)
	mux.HandleFunc(sdkGameStatusPath, s.handleSDKGameStatus)
	mux.HandleFunc("/api/v2/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"ok"}`))
	})
	// 离线启动时客户端先请求 cdn-aussetzen-heros.pinkcore.net 获取下载域名；
	// 该请求发生在登录前，必须由本地服务返回与原站一致的最小 JSON。
	mux.HandleFunc("/__offline/cdn_root", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// UnityWebRequest cold downloads bypass YAHA; point the client's CDN
		// root at the local plain-HTTP listener that serves offline_cache.
		_, _ = w.Write([]byte("{\n    \"cdn_domain\": \"http://127.0.0.1:8080\"\n}\n"))
	})
	// 往事回忆（Event Rewind）：POST /event_rewinds/{eventId} 解锁并扣回忆沙漏；模块 38。
	mux.HandleFunc("/event_rewinds/", s.handleEventRewind)
	mux.HandleFunc("/player/artifact/{uid}/upgrade", s.progressHandler(s.upgradeArtifactLocked))
	mux.HandleFunc("/player/artifact/{uid}/breakthrough", s.progressHandler(s.breakthroughArtifactLocked))
	mux.HandleFunc("/player/artifact/{uid}/break_through", s.progressHandler(s.breakthroughArtifactLocked))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if s.serveOfflineCDN(w, r) {
			return
		}
		if strings.Contains(r.URL.Path, "/player/artifact/") && r.Body != nil {
			b, _ := io.ReadAll(r.Body)
			s.log.Info("artifact debug", "method", r.Method, "path", r.URL.Path, "body", hex.EncodeToString(b))
		}
		w.WriteHeader(http.StatusOK)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		apiLog := r.Method == http.MethodGet || r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete || r.Method == http.MethodPatch
		// 只记路由和计时；登录头、查询串和请求体可能含客户端凭据。
		tw := &timingWriter{ResponseWriter: w}
		mux.ServeHTTP(tw, r)
		if apiLog {
			s.log.Info("offline api done", "method", r.Method, "path", r.URL.Path, "req_bytes", r.ContentLength,
				"status", tw.statusCode(), "bytes", tw.n, "dur_ms", time.Since(start).Milliseconds())
		}
	})
}

// timingWriter 记录状态码与响应字节数，用于定位客户端转圈卡顿（哪条接口耗时/体积异常）。
type timingWriter struct {
	http.ResponseWriter
	status int
	n      int
}

func (t *timingWriter) WriteHeader(c int) {
	t.status = c
	t.ResponseWriter.WriteHeader(c)
}

func (t *timingWriter) Write(b []byte) (int, error) {
	if t.status == 0 {
		t.status = http.StatusOK
	}
	n, err := t.ResponseWriter.Write(b)
	t.n += n
	return n, err
}

func (t *timingWriter) statusCode() int {
	if t.status == 0 {
		return http.StatusOK
	}
	return t.status
}

// tutorialFlags 返回存档中 TUTORIAL_FLAG_DATA 解码后的可读文本（用于判断教学步进）。
func (s *Server) tutorialFlags() string {
	s.mu.Lock()
	state := s.storageState
	s.mu.Unlock()
	return tutorialFlagsOf(state)
}

func (s *Server) isSignedIn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signedIn
}

func (s *Server) markSignedIn() {
	s.mu.Lock()
	s.signedIn = true
	s.mu.Unlock()
	s.saveProgress()
}

// tutorialFlagsOf 从 storage 消息里取 TUTORIAL_FLAG_DATA 的值并 base64 解码。
// 值格式：'!' + 一个标记字节 + base64 文本（E21/E22）。
func tutorialFlagsOf(state []byte) string {
	vals, _, err := decodeStorageEntries(state)
	if err != nil {
		return ""
	}
	v := vals["TUTORIAL_FLAG_DATA"]
	if flags, ok := tutorialFlagList(v); ok {
		return strings.Join(flags, ",")
	}
	if len(v) < 3 || v[0] != '!' {
		return ""
	}
	s := string(v[2:])
	if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
		return string(raw)
	}
	if raw, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return string(raw)
	}
	return ""
}

// tutorialRawLen 返回 TUTORIAL_FLAG_DATA 值 base64 解码后的字节数（比较新旧用）。
func tutorialRawLen(v []byte) int {
	if len(v) < 3 || v[0] != '!' {
		return len(v)
	}
	s := string(v[2:])
	if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
		return len(raw)
	}
	if raw, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return len(raw)
	}
	return len(v)
}

// applyCharacterDelta 把奖励类「玩家模块增量」响应并入 /login 快照并落盘，供签到等回放路由使用。
// 返回值把模块 2 换成快照当前值——旧回放增量带有抓包时的教程期档案，不能直接回给客户端。
func (s *Server) applyCharacterDelta(delta []byte) []byte {
	if len(delta) == 0 {
		return delta
	}
	s.mu.Lock()
	// 回放的未通关日常节点不能覆盖模块 16 的已发奖标记。
	delta = projectDailyCampaign(delta, s.loginBody)
	for _, mod := range []int{8, 11, passModule} {
		delta = replaceDeltaModule(delta, mod, loginModuleBlock(s.loginBody, mod))
	}
	merged, err := mergeLoginModules(s.loginBody, delta)
	if err == nil {
		err = s.writeLoginStateLocked(merged)
	}
	var body []byte
	if err == nil {
		body = replaceDeltaModule(delta, 2, loginModuleBlock(merged, 2))
		body = replaceDeltaModule(body, 3, loginModuleBlock(merged, 3))
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("apply login delta failed", "err", err)
		return delta
	}
	if len(body) == 0 {
		body = delta
	}
	return s.projectLocalPacks(body)
}

// loginModuleBlock 取登录快照里某模块号的原始块（外层是 { 模块号: 模块消息 } 的包装字节）。
func loginModuleBlock(login []byte, num int) []byte {
	_, blk2, err := splitBlk2(login)
	if err != nil {
		return nil
	}
	for _, f := range blk2 {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		fs, err := pbwire.Decode(f.Data)
		if err != nil || len(fs) == 0 || fs[0].Num != num {
			continue
		}
		return f.Data
	}
	return nil
}

// replaceDeltaModule 把玩家模块增量响应里某个模块号的块换成给定块，其余字段原样保留。
func replaceDeltaModule(delta []byte, num int, block []byte) []byte {
	if len(block) == 0 {
		return delta
	}
	fs, err := pbwire.Decode(delta)
	if err != nil {
		return delta
	}
	changed := false
	for i := range fs {
		if fs[i].Num != 2 || fs[i].Wire != 2 {
			continue
		}
		inner, err := pbwire.Decode(fs[i].Data)
		if err != nil || len(inner) == 0 || inner[0].Num != num {
			continue
		}
		fs[i].Data = block
		changed = true
	}
	if !changed {
		return delta
	}
	return encodeFields(fs)
}

// mergeLoginModules 把一份玩家模块增量并入 /login 快照的 #2（账号快照）。
// 增量响应结构：顶层 repeated #2，每个块解出来的首字段编号即模块号（E25 实测）；
// /login 的 #2 里也是同编号的 #2 块。同号模块整块替换，快照里没有的模块追加到末尾。
// 例外：模块 2（档案）永远保留快照值，增量里的 #2 来自旧抓包账号态，整块替换会冲掉等级/VIP/钱包进度。
func mergeLoginModules(login, delta []byte) ([]byte, error) {
	top, blk2, err := splitBlk2(login)
	if err != nil {
		return login, err
	}
	df, err := pbwire.Decode(delta)
	if err != nil {
		return login, err
	}
	modules := map[int][]byte{}
	var order []int
	for _, f := range df {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		fs, err := pbwire.Decode(f.Data)
		if err != nil || len(fs) == 0 {
			continue
		}
		id := fs[0].Num
		if _, seen := modules[id]; !seen {
			order = append(order, id)
		}
		modules[id] = f.Data
	}
	if len(modules) == 0 {
		return login, nil
	}
	changed := false
	for i := range blk2 {
		if blk2[i].Num != 2 || blk2[i].Wire != 2 {
			continue
		}
		fs, err := pbwire.Decode(blk2[i].Data)
		if err != nil || len(fs) == 0 {
			continue
		}
		if d, ok := modules[fs[0].Num]; ok {
			if fs[0].Num == 2 {
				// 档案模块（#2）：等级/经验/VIP/钱包等玩家进度由本服维护。回放增量（蜜室解锁/播放、签到）里的
				// #2 是抓包当时的教程期账号态（Lv2 / VIP1 / 金币 12500），整块替换会把 VIP17、Lv4 冲回新手态。
				delete(modules, fs[0].Num)
				continue
			}
			if fs[0].Num == 3 {
				// 背包模块（#3）：按 itemId 取数量并集，避免回放里的旧快照冲掉 GM 发放/已获得的数量。
				if m, err := mergeInventoryModules(blk2[i].Data, d); err == nil && len(m) > 0 {
					d = m
				}
			}
			blk2[i].Data = d
			delete(modules, fs[0].Num)
			changed = true
		}
	}
	for _, id := range order {
		d, ok := modules[id]
		if !ok {
			continue
		}
		blk2 = append(blk2, pbwire.Field{Num: 2, Wire: 2, Data: d})
		changed = true
	}
	if !changed {
		return login, nil
	}
	return rebuildBlk2(top, blk2), nil
}

// mergeStorage 把 PUT 请求体中的存储条目按 key 覆盖/追加进现有存储。
// 存储消息结构：repeated Entry field 1 { string key = 1; bytes value = 2; }。
func mergeStorage(cur, put []byte) []byte {
	vals, keys, err := decodeStorageEntries(cur)
	if err != nil {
		vals, keys = map[string][]byte{}, nil
	}
	pv, pk, err := decodeStorageEntries(put)
	if err != nil {
		return put
	}
	for _, k := range pk {
		if k == "TUTORIAL_FLAG_DATA" {
			if old, ok := vals[k]; ok {
				// 客户端偶尔会把更旧的教学旗标整批 PUT 回来（实测 23:12 那次把已完成的
				// 1-2/Exit~MissionReward/ErosLvUp/menututorialFin_Begin 冲回旧值，导致
				// 蜜室、抽卡、副本的指引反复出现）。教学进度只增不减：解出双方旗标做并集。
				// 旧实现比较压缩后长度，但 FastLZ 压缩长度与旗标数量不单调，会误判丢新旗标。
				if mergedTut, ok := mergeTutorialFlags(old, pv[k]); ok {
					vals[k] = mergedTut
					continue
				}
				if tutorialRawLen(old) > tutorialRawLen(pv[k]) {
					continue
				}
			}
		}
		if _, ok := vals[k]; !ok {
			keys = append(keys, k)
		}
		vals[k] = pv[k]
	}
	var out []byte
	for _, k := range keys {
		var e []byte
		e = pbwire.AppendBytes(e, 1, []byte(k))
		e = pbwire.AppendBytes(e, 2, vals[k])
		out = pbwire.AppendBytes(out, 1, e)
	}
	return out
}

func decodeStorageEntries(b []byte) (map[string][]byte, []string, error) {
	fields, err := pbwire.Decode(b)
	if err != nil {
		return nil, nil, err
	}
	vals := map[string][]byte{}
	var keys []string
	for _, f := range fields {
		if f.Num != 1 || f.Wire != 2 {
			continue
		}
		ef, err := pbwire.Decode(f.Data)
		if err != nil {
			continue
		}
		var key string
		var val []byte
		for _, e := range ef {
			switch e.Num {
			case 1:
				key = string(e.Data)
			case 2:
				val = e.Data
			}
		}
		if key == "" {
			continue
		}
		if _, ok := vals[key]; !ok {
			keys = append(keys, key)
		}
		vals[key] = val
	}
	return vals, keys, nil
}

// storageKeySummary 把 PUT 请求体里的 storage key 拼成一行（便于日志定位哪次 PUT 带回了旧的旗标）。
func storageKeySummary(b []byte, max int) string {
	_, keys, err := decodeStorageEntries(b)
	if err != nil {
		return ""
	}
	out := strings.Join(keys, ",")
	if len(out) > max {
		out = out[:max] + "…"
	}
	return out
}

// tutorialRawLenFromState 返回整份 storage 里 TUTORIAL_FLAG_DATA 解码后的字节数。
func tutorialRawLenFromState(state []byte) int {
	vals, _, err := decodeStorageEntries(state)
	if err != nil {
		return 0
	}
	return tutorialRawLen(vals["TUTORIAL_FLAG_DATA"])
}

func (s *Server) handleStorage(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		body := s.storageState
		if body == nil && !s.usesFreshStart() {
			body = s.storageBody
		}
		s.mu.Unlock()
		writeProto(w, body)
	case http.MethodPut, http.MethodPost:
		raw, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(raw) > 2 && raw[0] == 0x1f && raw[1] == 0x8b {
			if gz, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
				if dec, err := io.ReadAll(gz); err == nil {
					raw = dec
				}
				_ = gz.Close()
			}
		}
		s.mu.Lock()
		s.storageState = mergeStorage(s.storageState, raw)
		merged := s.storageState
		s.saveState(merged)
		s.mu.Unlock()
		s.log.Info("storage put", "bytes", len(raw), "keys", storageKeySummary(raw, 400), "tutorial_len_after", tutorialRawLenFromState(merged))
		writeProto(w, nil)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// saveState 把最新存档写到 data/state/storage.proto。
func (s *Server) saveState(b []byte) {
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		s.log.Warn("save state mkdir failed", "err", err)
		return
	}
	if err := os.WriteFile(filepath.Join(s.stateDir, "storage.proto"), b, 0o644); err != nil {
		s.log.Warn("save state failed", "err", err)
	}
}

// progress 是跨进程持久化的进度标记（教学/关卡/抽卡计数），避免重启后回到旧投影。
type progress struct {
	Cleared    bool           `json:"cleared"`
	Cleared102 bool           `json:"cleared102"`
	Cleared103 bool           `json:"cleared103,omitempty"`
	Stages     map[string]int `json:"stages,omitempty"`
	SignedIn   bool           `json:"signed_in"`
	GachaCount int            `json:"gacha_count"`
	GuideStep  int            `json:"guide_step,omitempty"`
}

func (s *Server) progressPath() string {
	return filepath.Join(s.stateDir, "progress.json")
}

func (s *Server) loadProgress() {
	s.guideStep = 0
	s.cleared, s.cleared102, s.cleared103, s.signedIn, s.gachaCount = false, false, false, false, 0
	s.stageStars = map[string]int{}
	b, err := os.ReadFile(s.progressPath())
	if err != nil || len(b) == 0 {
		return
	}
	var p progress
	if json.Unmarshal(b, &p) != nil {
		return
	}
	s.cleared = p.Cleared
	s.cleared102 = p.Cleared102
	s.cleared103 = p.Cleared103
	s.signedIn = p.SignedIn
	s.gachaCount = p.GachaCount
	s.guideStep = p.GuideStep
	for id, stars := range p.Stages {
		s.stageStars[id] = stars
	}
	// 旧存档兼容：cleared102/cleared103 布尔推出已通关关卡。
	if p.Cleared102 {
		if _, ok := s.stageStars[stage102ID]; !ok {
			s.stageStars[stage102ID] = stageClearStars
		}
	}
	if p.Cleared103 {
		if _, ok := s.stageStars[stage103ID]; !ok {
			s.stageStars[stage103ID] = stageClearStars
		}
	}
}

// clearedStageIDsLocked 返回已结算的关卡 id（排序后，保证投影结果稳定）。
func (s *Server) clearedStageIDsLocked() []string {
	if len(s.stageStars) == 0 {
		return nil
	}
	ids := make([]string, 0, len(s.stageStars))
	for id := range s.stageStars {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (s *Server) saveProgress() {
	s.mu.Lock()
	defer s.mu.Unlock() // 串行写盘，避免旧快照覆盖新进度。
	s.saveProgressLocked()
}

func (s *Server) saveProgressLocked() {
	p := progress{Cleared: s.cleared, Cleared102: s.cleared102, Cleared103: s.cleared103, Stages: s.stageStars, SignedIn: s.signedIn, GachaCount: s.gachaCount, GuideStep: s.guideStep}
	if err := os.MkdirAll(s.stateDir, 0o755); err != nil {
		s.log.Warn("save progress mkdir failed", "err", err)
		return
	}
	if b, err := json.Marshal(p); err == nil {
		if err := os.WriteFile(s.progressPath(), b, 0o644); err != nil {
			s.log.Warn("save progress failed", "err", err)
		}
	}
}

func writeProto(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
	if len(b) > 0 {
		_, _ = w.Write(b)
	}
}

func writeJSON(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if len(b) > 0 {
		_, _ = w.Write(b)
	}
}

// protoStringField 取 protobuf 顶层第一个编号为 num 的 length-delimited 字段，按 UTF-8 字符串返回。
func protoStringField(b []byte, num int) string {
	fields, err := pbwire.Decode(b)
	if err != nil {
		return ""
	}
	for _, f := range fields {
		if f.Num == num && f.Wire == 2 {
			return string(f.Data)
		}
	}
	return ""
}

// HostOf 返回请求 Host 去掉端口后的主机名（小写）。
func HostOf(host string) string {
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	return strings.ToLower(host)
}

// nextRev 递增并返回修订号（delta 响应尾部 field4）。离线合成的响应必须带上比客户端当前更大的修订号，
// 否则客户端会报「资料已更新」（E27）。
func (s *Server) nextRev() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nextRevLocked()
}

func (s *Server) nextRevLocked() uint64 {
	if s.rev < 100 {
		s.rev = 100
	}
	s.rev++
	return s.rev
}

// buildStageStart 按 POST /stage 请求体动态构造关卡启动响应，形态同抓包里的
// stage_start_easy0101 / stage_start_avg01b：
//
//	#1 { #1 区域("Main"), #2 章节("MainEasy2"), #3 stageId, #7 24 位 hex 令牌 }
//	#2 { #4 修订号, #5 1 }
//
// 请求缺章节时返回 nil（调用方回退到旧回放）。
func (s *Server) buildStageStart(reqBody []byte, stageID string) []byte {
	if stageID == "" {
		return nil
	}
	region := protoStringField(reqBody, 1)
	chapter := protoStringField(reqBody, 2)
	if region == "" {
		region = "Main"
	}
	if chapter == "" {
		return nil
	}
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil
	}
	head := pbwire.AppendBytes(nil, 1, []byte(region))
	head = pbwire.AppendBytes(head, 2, []byte(chapter))
	head = pbwire.AppendBytes(head, 3, []byte(stageID))
	head = pbwire.AppendBytes(head, 7, []byte(hex.EncodeToString(token[:])))
	out := pbwire.AppendBytes(nil, 1, head)
	s.mu.Lock()
	rev := s.nextRevLocked()
	s.mu.Unlock()
	upd := pbwire.AppendUvarint(nil, 4, rev)
	upd = pbwire.AppendUvarint(upd, 5, 1)
	return pbwire.AppendBytes(out, 2, upd)
}

// emptyDelta 构造「无数据变化」的玩家增量响应：只有 field4（修订号）与 field5（标志=1）。
func (s *Server) emptyDelta() []byte {
	var b []byte
	b = pbwire.AppendUvarint(b, 4, s.nextRev())
	b = pbwire.AppendUvarint(b, 5, 1)
	return b
}

// stampDelta 把回放响应尾部的 #4/#5 换成新的修订号，其余字段原样保留（E27）。
func (s *Server) stampDelta(body []byte) []byte {
	return stampDeltaWithRev(body, s.nextRev())
}

// stampDeltaWithRev 与 stampDelta 相同，但由调用方提供修订号，便于在持锁时一起推进 s.rev。
func stampDeltaWithRev(body []byte, rev uint64) []byte {
	fs, err := pbwire.Decode(body)
	if err != nil {
		return body
	}
	out := make([]byte, 0, len(body)+12)
	for _, f := range fs {
		if f.Num == 4 || f.Num == 5 {
			continue
		}
		switch f.Wire {
		case 0:
			out = pbwire.AppendUvarint(out, f.Num, f.Var)
		case 2:
			out = pbwire.AppendBytes(out, f.Num, f.Data)
		}
	}
	out = pbwire.AppendUvarint(out, 4, rev)
	out = pbwire.AppendUvarint(out, 5, 1)
	return out
}

// parseInvEntries 解析背包模块块（模块号 3）：返回 #3 字段里的条目列表。
func parseInvEntries(block []byte) ([]pbwire.Field, bool) {
	fs, err := pbwire.Decode(block)
	if err != nil {
		return nil, false
	}
	for _, f := range fs {
		if f.Num == 3 && f.Wire == 2 {
			es, err := pbwire.Decode(f.Data)
			if err != nil {
				return nil, false
			}
			return es, true
		}
	}
	return nil, false
}

// invEntryID 取背包条目（#1 {1: 物品 id, 2: {1: id, 2: 类型, 3: 数量}}）的物品 id。
func invEntryID(entry []byte) string {
	ef, err := pbwire.Decode(entry)
	if err != nil {
		return ""
	}
	for _, f := range ef {
		if f.Num == 1 && f.Wire == 2 {
			return string(f.Data)
		}
	}
	return ""
}

// invEntryCount 取背包条目的数量。
func invEntryCount(entry []byte) uint64 {
	ef, err := pbwire.Decode(entry)
	if err != nil {
		return 0
	}
	for _, f := range ef {
		if f.Num != 2 || f.Wire != 2 {
			continue
		}
		sub, err := pbwire.Decode(f.Data)
		if err != nil {
			return 0
		}
		for _, y := range sub {
			if y.Num == 3 && y.Wire == 0 {
				return y.Var
			}
		}
	}
	return 0
}

// mergeInventoryModules 合并两份背包模块（模块号 3）：按 itemId 取数量较大者并集；
// 目的地没有的条目追加。这样回放旧 delta 不会把 GM 发放或已获得的物品数量冲掉。
func mergeInventoryModules(dst, src []byte) ([]byte, error) {
	dstFields, err := pbwire.Decode(dst)
	if err != nil {
		return nil, err
	}
	dstEntries, ok := parseInvEntries(dst)
	if !ok {
		return nil, nil
	}
	srcEntries, ok2 := parseInvEntries(src)
	if !ok2 {
		return nil, nil
	}
	index := map[string]int{}
	for i, e := range dstEntries {
		if e.Num == 1 && e.Wire == 2 {
			if id := invEntryID(e.Data); id != "" {
				index[id] = i
			}
		}
	}
	for _, e := range srcEntries {
		if e.Num != 1 || e.Wire != 2 {
			continue
		}
		id := invEntryID(e.Data)
		if id == "" {
			continue
		}
		if i, ok := index[id]; ok {
			if invEntryCount(e.Data) > invEntryCount(dstEntries[i].Data) {
				dstEntries[i] = e
			}
			continue
		}
		index[id] = len(dstEntries)
		dstEntries = append(dstEntries, e)
	}
	for i, f := range dstFields {
		if f.Num == 3 && f.Wire == 2 {
			dstFields[i].Data = encodeFields(dstEntries)
			return encodeFields(dstFields), nil
		}
	}
	return nil, nil
}

// Captured tutorial rewards may include tutorial-only items. Keep them visible
// without replacing the user's inventory, pass or catalog with the recording.
func (s *Server) projectTutorialDelta(delta []byte) []byte {
	s.mu.Lock()
	login, account := s.loginBody, s.offlineAccount
	s.mu.Unlock()
	delta = projectReplayNickname(delta, account)
	inventory := loginModuleBlock(login, 3)
	out, _ := rewriteProjectionChildren(delta, 2, func(block []byte) ([]byte, bool) {
		if len(inventory) == 0 || gachaBytes(block, 3) == nil {
			return block, false
		}
		if merged, err := mergeInventoryModules(inventory, block); err == nil && len(merged) > 0 {
			return merged, true
		}
		return inventory, true
	})
	out = replaceDeltaModule(out, passModule, loginModuleBlock(login, passModule))
	return s.projectLocalPacks(projectClaimedStars(projectDailyCampaign(out, login), login))
}
