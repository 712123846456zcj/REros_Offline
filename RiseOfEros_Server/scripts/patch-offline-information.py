#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""离线修补客户端 INFORMATION_DATASET（msgpack [tables, schema]）。

活动总览卡片（Banner 轮播 + EventEntrance 入口卡）的红色倒计时条由该数据集的
EndTime 与 ShowTimer 两列驱动（模块 21 只作用于详情页时间范围）。离线永久化：
1. 对 Banner / EventEntrance 中 EndTime 落在 (NOW_EPOCH, PERMANENT_END) 的
   未来/进行中行，把 EndTime 改为 PERMANENT_END（1911265140 = 2030-07-26
   10:59:00 +08:00，同 Go permanentPoolEnd），并把同行 ShowTimer 置 False，
   卡片不再显示「N天N时 后结束」。
2. 已结束的历史活动（EndTime <= NOW_EPOCH）保持原样，避免活动总览被历史
   活动刷屏；StartTime 不动。

用法（幂等）：
    python patch-offline-information.py PATH [PATH ...]
    python patch-offline-information.py --check PATH [...]
PATH 例：
    RiseOfEros_Server/data/offline_cdn/information_ds
    <pkg>/offline_cache/anvil/INFORMATION_DATASET/869e99dac5f59aa5cd0d2000045c04f6d69b8896
"""
import os
import sys

import msgpack

NOW_EPOCH = 1798732800      # 2027-01-01 00:00 +08:00（本版修补基准）
PERMANENT_END = 1911265140  # 2030-07-26 10:59:00 +08:00，同 Go permanentPoolEnd

TABLES = ("Banner", "EventEntrance")


def load(path):
    with open(path, "rb") as fh:
        raw = fh.read()
    obj = msgpack.unpackb(raw, raw=False, strict_map_key=False)
    if not isinstance(obj, list) or len(obj) != 2:
        raise SystemExit("%s: not a [tables, schema] msgpack file" % path)
    tables, schema = obj
    if not isinstance(tables, dict) or not isinstance(schema, dict):
        raise SystemExit("%s: unexpected dataset layout" % path)
    if msgpack.packb(obj, use_bin_type=True) != raw:
        raise SystemExit("%s: msgpack round-trip is not byte-identical; refusing to patch" % path)
    return raw, obj, tables, schema


def patch(obj, tables, schema, verbose):
    changes = []
    for table in TABLES:
        rows = tables.get(table)
        if not isinstance(rows, list) or table not in schema:
            continue
        colnames = schema[table][0]
        if "EndTime" not in colnames:
            continue
        end_ci = colnames.index("EndTime")
        show_ci = colnames.index("ShowTimer") if "ShowTimer" in colnames else -1
        for ri, row in enumerate(rows):
            if not isinstance(row, list) or end_ci >= len(row):
                continue
            v = row[end_ci]
            if isinstance(v, int) and not isinstance(v, bool) and NOW_EPOCH < v < PERMANENT_END:
                changes.append((table, ri, "EndTime", v, PERMANENT_END))
                row[end_ci] = PERMANENT_END
                if show_ci >= 0 and show_ci < len(row) and row[show_ci] is not False:
                    changes.append((table, ri, "ShowTimer", row[show_ci], False))
                    row[show_ci] = False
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
