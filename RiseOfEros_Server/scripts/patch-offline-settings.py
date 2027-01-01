#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""离线修补客户端 SETTINGS_DATASET（msgpack [tables, schema]）。

做两件事（幂等，可重复执行）：
1. 活动表结束时间统一改为常驻时间窗终点 1911265140（= Go permanentPoolEnd，
   2030-07-26 10:59:00 +08:00，高于客户端 TimeUtility.IsTimeUnlimited 阈值），
   让活动总览卡片的静态倒计时消失；服务器模块 21/53 等已单独归一化。
2. BattleSuitOutfit 的 amano_1_outfit1（朱弦圣谕）行补齐离线商品 id 并清空
   活动获取途径字段，避免外观页显示「晓世之愈觉醒活动奖励 / 前往」。

用法：
    python patch-offline-settings.py PATH [PATH ...]
    python patch-offline-settings.py --check PATH [...]   # 只检查不写
PATH 为 settings 数据集文件，例如：
    RiseOfEros_Server/data/offline_cdn/settings_ds
    <pkg>/offline_cache/anvil/SETTINGS_DATASET/8e142e26af12d2e811785a5f0954d96e114a23df
"""
import os
import sys

import msgpack

PERMANENT_END = 1911265140  # 同 Go internal/offline/gacha_schedule.go permanentPoolEnd
NOW_EPOCH = 1798732800      # 2027-01-01 00:00 +08:00；晚于此时刻、早于 PERMANENT_END 的结束时间都永久化
OLD_EVENT_ENDS = {1799117940, 1799117999, 1799722740, 1803265140}

# 表名 -> 需要永久化的结束时间列
EVENT_END_COLS = {
    "AwakenEvent": ("EndTime",),
    "BrickEvent": ("EndTime",),
    "MissionCalendar": ("EndTime",),
    "Survey": ("EndTime",),
    "TrialGroups": ("EndTime",),
    "ErosSpotlightRoom": ("EventEnd",),
    "ItemExpire": ("ExpireDate",),
    "ItemRefill": ("EndTime",),
    "SpecialResearchChapter": ("EndTime",),
    "Tower2Event": ("EndTime",),
    "Tower2Chapter": ("EndTime",),
}

OUTFIT_TABLE = "BattleSuitOutfit"
OUTFIT_ID = "amano_1_outfit1"
OUTFIT_PATCH = {
    "CommodityID": "ShopOutfit_amano_1_outfit1",
    "ObtainWayKey": "",
    "NavigatePageName": "",
    "NavigateParams": "",
}


def load(path):
    with open(path, "rb") as fh:
        raw = fh.read()
    obj = msgpack.unpackb(raw, raw=False, strict_map_key=False)
    if not isinstance(obj, list) or len(obj) != 2:
        raise SystemExit("%s: not a [tables, schema] msgpack file" % path)
    tables, schema = obj
    if not isinstance(tables, dict) or not isinstance(schema, dict):
        raise SystemExit("%s: unexpected dataset layout" % path)
    # 确认「解包 -> 重新打包」逐字节一致，否则不动文件，避免破坏客户端读取。
    if msgpack.packb(obj, use_bin_type=True) != raw:
        raise SystemExit("%s: msgpack round-trip is not byte-identical; refusing to patch" % path)
    return raw, obj, tables, schema


def patch(obj, tables, schema, verbose):
    changes = []

    for table, cols in EVENT_END_COLS.items():
        rows = tables.get(table)
        if not isinstance(rows, list) or table not in schema:
            continue
        colnames = schema[table][0]
        for ci, col in enumerate(colnames):
            if col not in cols:
                continue
            for ri, row in enumerate(rows):
                if not isinstance(row, list) or ci >= len(row):
                    continue
                v = row[ci]
                if isinstance(v, int) and not isinstance(v, bool) and (v in OLD_EVENT_ENDS or NOW_EPOCH < v < PERMANENT_END):
                    row[ci] = PERMANENT_END
                    changes.append((table, ri, col, v, PERMANENT_END))

    rows = tables.get(OUTFIT_TABLE)
    if isinstance(rows, list) and OUTFIT_TABLE in schema:
        colnames = schema[OUTFIT_TABLE][0]
        for ri, row in enumerate(rows):
            if not isinstance(row, list):
                continue
            if "OutfitId" not in colnames or colnames.index("OutfitId") >= len(row):
                continue
            if row[colnames.index("OutfitId")] != OUTFIT_ID:
                continue
            for col, new in OUTFIT_PATCH.items():
                if col not in colnames or colnames.index(col) >= len(row):
                    continue
                ci = colnames.index(col)
                if row[ci] != new:
                    changes.append((OUTFIT_TABLE, ri, col, row[ci], new))
                    row[ci] = new

    if verbose:
        for table, ri, col, old, new in changes:
            print("  %s[%d].%s: %r -> %r" % (table, ri, col, old, new))
    return changes


def process(path, check_only):
    raw, obj, tables, schema = load(path)
    changes = patch(obj, tables, schema, verbose=not check_only)
    if not changes:
        print("unchanged: %s" % path)
        return 0
    if check_only:
        print("needs patch (%d cells): %s" % (len(changes), path))
        return 1
    packed = msgpack.packb(obj, use_bin_type=True)
    if packed == raw:
        raise SystemExit("%s: patch produced identical bytes" % path)
    tmp = path + ".patch.tmp"
    with open(tmp, "wb") as fh:
        fh.write(packed)
    os.replace(tmp, path)
    print("patched %d cells: %s (%d -> %d bytes)" % (len(changes), path, len(raw), len(packed)))
    return 0


def main(argv):
    check_only = False
    paths = []
    for arg in argv[1:]:
        if arg == "--check":
            check_only = True
        else:
            paths.append(arg)
    if not paths:
        print(__doc__)
        return 2
    rc = 0
    for path in paths:
        if not os.path.isfile(path):
            print("missing: %s" % path)
            rc = 2
            continue
        rc = max(rc, process(path, check_only))
    return rc


if __name__ == "__main__":
    sys.exit(main(sys.argv))
