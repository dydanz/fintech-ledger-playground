"""Animated high-level system diagram of fintech-ledger-playground.

Draws the services (clients, core engine, money-out, banks, observability)
and traces one top-up and one withdrawal through them, step by step, with a
caption per step. Frames are drawn with cairo and encoded by ffmpeg.

Requirements: Python 3 with cairocffi (pip install cairocffi), ffmpeg, and
the Inter font (any sans-serif works, with slightly different spacing).

Usage (from the repo root):
    python3 scripts/diagrams/system_overview.py docs/images/system-overview.gif
    python3 scripts/diagrams/system_overview.py frame.png --still 21   # one frame, at 21 s

The layout is in `nodes` and `paths`, and the story in `SCENES`: edit those
when a service is added, renamed or rewired, then regenerate.
"""
import math
import subprocess
import sys

import cairocffi as cairo

W, H = 1280, 720
FPS = 15
FONT = "Inter"

# ---------------------------------------------------------------- palette
BG = (0.973, 0.976, 0.984)
INK = (0.106, 0.133, 0.188)
MUTED = (0.42, 0.45, 0.52)
LINE = (0.78, 0.80, 0.84)
ZONES = {
    "clients": ((0.93, 0.95, 0.99), (0.55, 0.62, 0.80), "Clients"),
    "core": ((0.92, 0.97, 0.94), (0.30, 0.60, 0.42), "Core engine"),
    "money": ((0.99, 0.95, 0.90), (0.80, 0.52, 0.22), "Money-out"),
    "banks": ((0.95, 0.94, 0.98), (0.48, 0.42, 0.70), "Banks"),
    "obs": ((0.94, 0.95, 0.96), (0.50, 0.53, 0.58), "Observability"),
}
NODE_FILL = (1, 1, 1)
C_MONEY = (0.11, 0.62, 0.42)   # money / journal
C_EVENT = (0.20, 0.45, 0.85)   # events on Kafka
C_BANK = (0.85, 0.50, 0.12)    # bank calls
C_FRAUD = (0.82, 0.22, 0.25)   # freeze
C_LOG = (0.45, 0.48, 0.55)     # logs

# ---------------------------------------------------------------- layout
zones = {
    "clients": (30, 100, 170, 405),
    "core": (230, 100, 440, 305),
    "money": (690, 100, 420, 305),
    "banks": (1130, 100, 120, 305),
    "obs": (230, 518, 1020, 92),
}
KAFKA = (230, 440, 1020, 48)   # x, y, w, h

# name: (cx, cy, w, h, title, subtitle, kind)
nodes = {
    "rina": (115, 150, 140, 54, "Rina", "wallet app", "box"),
    "wallet": (115, 258, 140, 54, "wallet backend", "payments client", "box"),
    "console": (115, 430, 140, 54, "ledger-console", "ops & demo UI", "box"),
    "iam": (305, 145, 130, 50, "iam-api", "login · access", "box"),
    "ledger": (305, 250, 130, 56, "ledger-api", "debit · credit · void", "box"),
    "redis": (305, 360, 130, 48, "Redis", "idempotency cache", "box"),
    "pg": (470, 250, 130, 104, "Postgres", "journal · balances", "db"),
    "worker": (470, 360, 130, 48, "ledger-worker", "outbox · auditor", "box"),
    "payout": (602, 145, 120, 50, "payout-adapter", "core's way out", "box"),
    "fraud": (602, 360, 120, 48, "fraud-engine", "watches settlements", "box"),
    "mom": (790, 200, 150, 64, "money-out-middleware", "route · dispatch · ask", "box"),
    "momdb": (760, 330, 92, 50, "money_out", "journal", "db"),
    "bmwa": (990, 135, 150, 44, "bank-middleware-a", "", "box"),
    "bmwb": (990, 215, 150, 44, "bank-middleware-b", "", "box"),
    "bmwc": (990, 295, 150, 44, "bank-middleware-c", "", "box"),
    "bmwd": (990, 375, 150, 44, "bank-middleware-d", "", "box"),
    "banka": (1190, 135, 96, 44, "Bank A", "simulator", "bank"),
    "bankb": (1190, 215, 96, 44, "Bank B", "simulator", "bank"),
    "bankc": (1190, 295, 96, 44, "Bank C", "simulator", "bank"),
    "bankd": (1190, 375, 96, 44, "Bank D", "simulator", "bank"),
    "alloy": (430, 570, 130, 46, "Alloy", "collects JSON logs", "box"),
    "loki": (660, 570, 130, 46, "Loki", "stores them", "box"),
    "grafana": (890, 570, 130, 46, "Grafana", "dashboards · alerts", "box"),
}

# Paths as polylines (also drawn faintly as static connectors).
paths = {
    "rina_wallet": [(115, 177), (115, 231)],
    "wallet_ledger": [(185, 258), (240, 258)],
    "ledger_redis": [(305, 278), (305, 336)],
    "redis_ledger": [(305, 336), (305, 278)],
    "ledger_pg": [(370, 250), (405, 250)],
    "pg_worker": [(470, 302), (470, 336)],
    "worker_kafka": [(470, 384), (470, 452)],
    "kafka_fraud": [(602, 452), (602, 384)],
    "fraud_ledger": [(602, 336), (602, 318), (386, 318), (386, 266), (370, 266)],
    "wallet_payout": [(185, 248), (212, 248), (212, 80), (602, 80), (602, 120)],
    "payout_ledger": [(542, 145), (386, 145), (386, 234), (370, 234)],
    "payout_kafka": [(662, 145), (676, 145), (676, 452)],
    "kafka_mom": [(845, 452), (845, 232)],
    "mom_kafka": [(845, 232), (845, 452)],
    "kafka_payout": [(676, 452), (676, 145), (662, 145)],
    "mom_bmwa": [(865, 190), (895, 190), (895, 135), (915, 135)],
    "bmwa_mom": [(915, 135), (895, 135), (895, 190), (865, 190)],
    "bmwa_banka": [(1065, 135), (1142, 135)],
    "banka_bmwa": [(1142, 135), (1065, 135)],
    "mom_momdb": [(760, 232), (760, 305)],
    "console_iam": [(185, 430), (222, 430), (222, 145), (240, 145)],
    "log_core": [(450, 406), (450, 547)],
    "log_money": [(1000, 406), (1000, 532), (470, 532), (470, 547)],
    "alloy_loki": [(495, 570), (595, 570)],
    "loki_grafana": [(725, 570), (825, 570)],
}
# static-only connectors (MOM to the other bank middlewares, and on to banks)
static_extra = [
    [(895, 190), (895, 215), (915, 215)],
    [(895, 215), (895, 295), (915, 295)],
    [(895, 295), (895, 375), (915, 375)],
    [(1065, 215), (1142, 215)],
    [(1065, 295), (1142, 295)],
    [(1065, 375), (1142, 375)],
]
static_arrows = [
    "rina_wallet", "wallet_ledger", "ledger_redis", "ledger_pg", "pg_worker",
    "worker_kafka", "kafka_fraud", "wallet_payout", "payout_ledger", "payout_kafka",
    "kafka_mom", "mom_bmwa", "bmwa_banka", "mom_momdb", "console_iam",
    "log_core", "log_money", "alloy_loki", "loki_grafana",
]

# ---------------------------------------------------------------- timeline
# Each scene: (start_s, end_s, caption_title, caption_body, [events])
# event: ("move", path, t0, t1, color, label) | ("glow", node, t0, t1, color)
#        ("tag", x, y, text, t0, t1, color)
SCENES = [
    (0.0, 2.6, "How money moves", "A high-level map of fintech-ledger-playground: one top-up, then one withdrawal, end to end.", [
        ("glow", "rina", 0.6, 2.6, C_MONEY),
    ]),
    (2.6, 8.4, "1 · Top-up", "ledger-api checks the idempotency key, then writes a balanced journal entry and the new balance in one transaction.", [
        ("move", "rina_wallet", 2.8, 3.5, C_MONEY, "Rp500,000"),
        ("move", "wallet_ledger", 3.5, 4.1, C_MONEY, ""),
        ("glow", "ledger", 4.1, 8.4, C_MONEY),
        ("move", "ledger_redis", 4.3, 4.9, C_EVENT, "key seen?"),
        ("move", "redis_ledger", 5.0, 5.6, C_EVENT, ""),
        ("move", "ledger_pg", 5.8, 6.4, C_MONEY, ""),
        ("glow", "pg", 6.4, 8.4, C_MONEY),
        ("tag", 470, 314, "+500,000 Rina  −500,000 clearing", 6.5, 8.4, C_MONEY),
    ]),
    (8.4, 13.0, "2 · The outbox", "The event is saved with the money, then published to Kafka. fraud-engine watches every settlement and can freeze an account.", [
        ("glow", "pg", 8.4, 9.4, C_EVENT),
        ("move", "pg_worker", 8.6, 9.2, C_EVENT, ""),
        ("glow", "worker", 9.2, 10.4, C_EVENT),
        ("move", "worker_kafka", 9.4, 10.2, C_EVENT, "TransactionSettled"),
        ("glow", "kafka", 10.2, 11.0, C_EVENT),
        ("move", "kafka_fraud", 10.6, 11.2, C_EVENT, ""),
        ("glow", "fraud", 11.2, 13.0, C_FRAUD),
        ("move", "fraud_ledger", 11.6, 12.7, C_FRAUD, "freeze if suspicious"),
    ]),
    (13.0, 19.0, "3 · Withdrawal", "payout-adapter debits Rina into payout_clearing, so she can't spend it twice, then sends one do_transfer command.", [
        ("move", "rina_wallet", 13.2, 13.8, C_MONEY, "withdraw"),
        ("move", "wallet_payout", 13.8, 15.2, C_MONEY, ""),
        ("glow", "payout", 15.2, 19.0, C_MONEY),
        ("move", "payout_ledger", 15.4, 16.2, C_MONEY, "debit"),
        ("move", "ledger_pg", 16.2, 16.7, C_MONEY, ""),
        ("glow", "pg", 16.7, 18.0, C_MONEY),
        ("tag", 470, 314, "−500,000 Rina  +500,000 payout_clearing", 16.7, 18.0, C_MONEY),
        ("move", "payout_kafka", 17.6, 18.4, C_EVENT, "do_transfer"),
        ("move", "kafka_mom", 18.4, 19.0, C_EVENT, ""),
    ]),
    (19.0, 25.0, "4 · Route and send", "MOM picks a bank by health, risk and cost, then signs the request. Each bank middleware speaks one bank's dialect.", [
        ("glow", "mom", 19.0, 25.0, C_BANK),
        ("move", "mom_momdb", 19.2, 19.7, C_BANK, ""),
        ("tag", 790, 142, "route by health · risk · cost", 19.4, 21.4, C_BANK),
        ("glow", "bmwa", 20.4, 23.6, C_BANK),
        ("move", "mom_bmwa", 20.6, 21.4, C_BANK, "signed"),
        ("move", "bmwa_banka", 21.6, 22.2, C_BANK, ""),
        ("glow", "banka", 22.2, 23.4, C_BANK),
        ("move", "banka_bmwa", 22.8, 23.4, C_MONEY, ""),
        ("move", "bmwa_mom", 23.4, 24.2, C_MONEY, "SUCCEEDED"),
    ]),
    (25.0, 30.0, "5 · The result comes home", "Success keeps the debit; a failure voids it and Rina gets her money back. Done means the core has acknowledged.", [
        ("move", "mom_kafka", 25.2, 25.9, C_EVENT, "result"),
        ("move", "kafka_payout", 25.9, 26.9, C_EVENT, ""),
        ("glow", "payout", 26.9, 28.6, C_MONEY),
        ("tag", 602, 104, "debit final · or void", 27.0, 28.6, C_MONEY),
        ("move", "payout_kafka", 28.0, 28.8, C_EVENT, "core-ack"),
        ("move", "kafka_mom", 28.8, 29.5, C_EVENT, ""),
        ("glow", "mom", 29.5, 30.0, C_MONEY),
    ]),
    (30.0, 34.5, "6 · Watching it all", "Every service logs one JSON event per critical step. Reconcilers check the journal, the banks and the acks every night.", [
        ("glow", "worker", 30.0, 34.5, C_LOG),
        ("move", "log_core", 30.2, 31.0, C_LOG, ""),
        ("move", "log_money", 30.4, 31.6, C_LOG, ""),
        ("glow", "alloy", 31.0, 34.5, C_LOG),
        ("move", "alloy_loki", 31.8, 32.4, C_LOG, ""),
        ("glow", "loki", 32.4, 34.5, C_LOG),
        ("move", "loki_grafana", 32.6, 33.2, C_LOG, ""),
        ("glow", "grafana", 33.2, 34.5, C_LOG),
    ]),
]
TOTAL = SCENES[-1][1]


# ---------------------------------------------------------------- helpers
def rrect(cr, x, y, w, h, r):
    cr.new_sub_path()
    cr.arc(x + w - r, y + r, r, -math.pi / 2, 0)
    cr.arc(x + w - r, y + h - r, r, 0, math.pi / 2)
    cr.arc(x + r, y + h - r, r, math.pi / 2, math.pi)
    cr.arc(x + r, y + r, r, math.pi, 3 * math.pi / 2)
    cr.close_path()


def text(cr, s, x, y, size, color, weight=cairo.FONT_WEIGHT_NORMAL, align="center"):
    cr.select_font_face(FONT, cairo.FONT_SLANT_NORMAL, weight)
    cr.set_font_size(size)
    ext = cr.text_extents(s)
    if align == "center":
        x0 = x - ext[4] / 2
    elif align == "right":
        x0 = x - ext[4]
    else:
        x0 = x
    cr.set_source_rgb(*color)
    cr.move_to(x0, y)
    cr.show_text(s)
    return ext[4]


def text_width(cr, s, size, weight=cairo.FONT_WEIGHT_NORMAL):
    cr.select_font_face(FONT, cairo.FONT_SLANT_NORMAL, weight)
    cr.set_font_size(size)
    return cr.text_extents(s)[4]


def wrap(cr, s, size, maxw):
    words, lines, cur = s.split(), [], ""
    for w_ in words:
        t = (cur + " " + w_).strip()
        if text_width(cr, t, size) > maxw and cur:
            lines.append(cur)
            cur = w_
        else:
            cur = t
    if cur:
        lines.append(cur)
    return lines


def polyline(cr, pts):
    cr.move_to(*pts[0])
    for p in pts[1:]:
        cr.line_to(*p)


def arrowhead(cr, pts, color, size=7):
    (x0, y0), (x1, y1) = pts[-2], pts[-1]
    a = math.atan2(y1 - y0, x1 - x0)
    cr.set_source_rgb(*color)
    cr.move_to(x1, y1)
    cr.line_to(x1 - size * math.cos(a - 0.45), y1 - size * math.sin(a - 0.45))
    cr.line_to(x1 - size * math.cos(a + 0.45), y1 - size * math.sin(a + 0.45))
    cr.close_path()
    cr.fill()


def seg_lengths(pts):
    ls = [math.dist(pts[i], pts[i + 1]) for i in range(len(pts) - 1)]
    return ls, sum(ls)


def point_at(pts, f):
    ls, total = seg_lengths(pts)
    d = max(0.0, min(1.0, f)) * total
    for i, L in enumerate(ls):
        if d <= L or i == len(ls) - 1:
            t = 0 if L == 0 else d / L
            (x0, y0), (x1, y1) = pts[i], pts[i + 1]
            return x0 + (x1 - x0) * t, y0 + (y1 - y0) * t
        d -= L
    return pts[-1]


def sub_path(pts, f0, f1):
    """Points of the polyline between fractions f0 and f1."""
    ls, total = seg_lengths(pts)
    d0, d1 = f0 * total, f1 * total
    out, acc = [point_at(pts, f0)], 0.0
    for i, L in enumerate(ls):
        if d0 < acc + L < d1:
            out.append(pts[i + 1])
        acc += L
    out.append(point_at(pts, f1))
    return out


def ease(t):
    t = max(0.0, min(1.0, t))
    return t * t * (3 - 2 * t)


def node_rect(n):
    cx, cy, w, h = nodes[n][:4]
    return cx - w / 2, cy - h / 2, w, h


# ---------------------------------------------------------------- static layer
def draw_static(cr):
    cr.set_source_rgb(*BG)
    cr.paint()

    text(cr, "fintech-ledger-playground", 30, 48, 24, INK, cairo.FONT_WEIGHT_BOLD, "left")
    text(cr, "· system overview", 30 + text_width(cr, "fintech-ledger-playground", 24, cairo.FONT_WEIGHT_BOLD) + 10,
         48, 20, MUTED, align="left")

    for key, (x, y, w, h) in zones.items():
        fill, stroke, label = ZONES[key]
        rrect(cr, x, y, w, h, 14)
        cr.set_source_rgb(*fill)
        cr.fill_preserve()
        cr.set_source_rgb(*stroke)
        cr.set_line_width(1.2)
        cr.stroke()
        if key == "obs":
            text(cr, label.upper(), x + 14, y + 20, 11, stroke, cairo.FONT_WEIGHT_BOLD, "left")
        elif key == "banks":
            text(cr, label.upper(), x + 4, y - 8, 11, stroke, cairo.FONT_WEIGHT_BOLD, "left")
        else:
            text(cr, label.upper(), x + 12, y + h - 10, 11, stroke, cairo.FONT_WEIGHT_BOLD, "left")

    # Kafka band
    x, y, w, h = KAFKA
    rrect(cr, x, y, w, h, 10)
    cr.set_source_rgb(0.90, 0.93, 0.99)
    cr.fill_preserve()
    cr.set_source_rgb(*C_EVENT)
    cr.set_line_width(1.2)
    cr.stroke()
    text(cr, "Kafka", x + 16, y + 30, 15, C_EVENT, cairo.FONT_WEIGHT_BOLD, "left")
    text(cr, "TransactionSettled  ·  do_transfer  ·  results  ·  core-acks  ·  bank events  ·  journal",
         x + w / 2 + 60, y + 29, 12, (0.35, 0.47, 0.72))

    # connectors
    cr.set_line_width(1.4)
    for pts in static_extra:
        cr.set_source_rgb(*LINE)
        polyline(cr, pts)
        cr.stroke()
        arrowhead(cr, pts, LINE, 6)
    for name in static_arrows:
        pts = paths[name]
        cr.set_source_rgb(*LINE)
        if name.startswith("log_"):
            cr.set_dash([3, 4])
        polyline(cr, pts)
        cr.stroke()
        cr.set_dash([])
        arrowhead(cr, pts, LINE, 6)
    # freeze path dashed
    cr.set_source_rgb(0.90, 0.75, 0.76)
    cr.set_dash([5, 4])
    polyline(cr, paths["fraud_ledger"])
    cr.stroke()
    cr.set_dash([])
    arrowhead(cr, paths["fraud_ledger"], (0.90, 0.75, 0.76), 6)

    text(cr, "JSON logs", 1008, 470 - 44, 11, MUTED, align="left")

    for n in nodes:
        draw_node(cr, n)

    # caption bar frame
    rrect(cr, 30, 630, 1220, 74, 12)
    cr.set_source_rgb(1, 1, 1)
    cr.fill_preserve()
    cr.set_source_rgb(*LINE)
    cr.set_line_width(1)
    cr.stroke()


def draw_node(cr, n, glow=None, alpha=0.0):
    cx, cy, w, h, title, sub, kind = nodes[n]
    x, y = cx - w / 2, cy - h / 2
    if glow is not None and alpha > 0:
        for i, a in enumerate((0.10, 0.16, 0.24)):
            pad = 9 - i * 3
            rrect(cr, x - pad, y - pad, w + 2 * pad, h + 2 * pad, 12 + pad)
            cr.set_source_rgba(*glow, a * alpha)
            cr.fill()
    if kind == "db":
        e = 9
        cr.set_source_rgb(*NODE_FILL)
        cr.rectangle(x, y + e, w, h - 2 * e)
        cr.fill()
        cr.save()
        cr.translate(cx, y + h - e)
        cr.scale(w / 2, e)
        cr.arc(0, 0, 1, 0, math.pi)
        cr.restore()
        cr.fill()
        cr.save()
        cr.translate(cx, y + e)
        cr.scale(w / 2, e)
        cr.arc(0, 0, 1, 0, 2 * math.pi)
        cr.restore()
        cr.fill()
        stroke = glow if (glow and alpha > 0.3) else (0.55, 0.58, 0.64)
        cr.set_source_rgb(*stroke)
        cr.set_line_width(1.4)
        cr.save(); cr.translate(cx, y + e); cr.scale(w / 2, e); cr.arc(0, 0, 1, 0, 2 * math.pi); cr.restore(); cr.stroke()
        cr.save(); cr.translate(cx, y + h - e); cr.scale(w / 2, e); cr.arc(0, 0, 1, 0, math.pi); cr.restore(); cr.stroke()
        cr.move_to(x, y + e); cr.line_to(x, y + h - e); cr.stroke()
        cr.move_to(x + w, y + e); cr.line_to(x + w, y + h - e); cr.stroke()
        ty = cy + (4 if sub else 5)
    else:
        rrect(cr, x, y, w, h, 9)
        cr.set_source_rgb(*NODE_FILL)
        if kind == "bank":
            cr.set_source_rgb(0.98, 0.97, 1.0)
        cr.fill_preserve()
        stroke = glow if (glow and alpha > 0.3) else (0.62, 0.65, 0.70)
        cr.set_source_rgb(*stroke)
        cr.set_line_width(1.6 if (glow and alpha > 0.3) else 1.1)
        cr.stroke()
        ty = cy - 1 if sub else cy + 5
    size = 13.5 if text_width(cr, title, 13.5, cairo.FONT_WEIGHT_BOLD) < w - 14 else 12
    text(cr, title, cx, ty, size, INK, cairo.FONT_WEIGHT_BOLD)
    if sub:
        text(cr, sub, cx, ty + 16, 11, MUTED)


# ---------------------------------------------------------------- frames
def scene_at(t):
    for s in SCENES:
        if s[0] <= t < s[1]:
            return s
    return SCENES[-1]


def draw_frame(cr, static, t):
    cr.set_source_surface(static, 0, 0)
    cr.paint()
    scene = scene_at(t)

    # glows
    for s in SCENES:
        for ev in s[4]:
            if ev[0] != "glow":
                continue
            _, n, t0, t1, col = ev
            if not (t0 - 0.3 <= t <= t1 + 0.3):
                continue
            a = min(ease((t - t0 + 0.3) / 0.3), ease((t1 + 0.3 - t) / 0.3))
            if n == "kafka":
                x, y, w, h = KAFKA
                rrect(cr, x - 4, y - 4, w + 8, h + 8, 14)
                cr.set_source_rgba(*col, 0.18 * a)
                cr.fill()
                continue
            draw_node(cr, n, col, a)

    # moving packets and lit paths
    for s in SCENES:
        for ev in s[4]:
            if ev[0] != "move":
                continue
            _, p, t0, t1, col, label = ev
            pts = paths[p]
            if t0 <= t <= t1 + 0.35:
                f = ease((t - t0) / (t1 - t0))
                fade = 1.0 if t <= t1 else max(0.0, 1 - (t - t1) / 0.35)
                # lit trail
                lit = sub_path(pts, max(0.0, f - 0.55), f) if f > 0 else [pts[0], pts[0]]
                cr.set_source_rgba(*col, 0.55 * fade)
                cr.set_line_width(3.2)
                cr.set_line_cap(cairo.LINE_CAP_ROUND)
                cr.set_line_join(cairo.LINE_JOIN_ROUND)
                polyline(cr, lit)
                cr.stroke()
                x, y = point_at(pts, f)
                for r, a in ((13, 0.12), (9, 0.22)):
                    cr.arc(x, y, r, 0, 2 * math.pi)
                    cr.set_source_rgba(*col, a * fade)
                    cr.fill()
                cr.arc(x, y, 6, 0, 2 * math.pi)
                cr.set_source_rgba(*col, fade)
                cr.fill()
                cr.arc(x, y, 2.4, 0, 2 * math.pi)
                cr.set_source_rgba(1, 1, 1, fade)
                cr.fill()
                if label and t <= t1:
                    lw = text_width(cr, label, 11.5, cairo.FONT_WEIGHT_BOLD) + 14
                    lx, ly = x + 12, y - 26
                    if lx + lw > W - 10:
                        lx = x - 12 - lw
                    rrect(cr, lx, ly, lw, 20, 10)
                    cr.set_source_rgba(*col, 0.95 * fade)
                    cr.fill()
                    text(cr, label, lx + lw / 2, ly + 14, 11.5, (1, 1, 1), cairo.FONT_WEIGHT_BOLD)

    # tags (static captions near nodes)
    for s in SCENES:
        for ev in s[4]:
            if ev[0] != "tag":
                continue
            _, x, y, label, t0, t1, col = ev
            if not (t0 <= t <= t1):
                continue
            a = min(ease((t - t0) / 0.25), ease((t1 - t) / 0.25))
            lw = text_width(cr, label, 11.5, cairo.FONT_WEIGHT_BOLD) + 16
            rrect(cr, x - lw / 2, y - 10, lw, 21, 10)
            cr.set_source_rgba(1, 1, 1, 0.96 * a)
            cr.fill_preserve()
            cr.set_source_rgba(*col, a)
            cr.set_line_width(1.3)
            cr.stroke()
            cr.select_font_face(FONT, cairo.FONT_SLANT_NORMAL, cairo.FONT_WEIGHT_BOLD)
            cr.set_font_size(11.5)
            ext = cr.text_extents(label)
            cr.set_source_rgba(*col, a)
            cr.move_to(x - ext[4] / 2, y + 5)
            cr.show_text(label)

    # caption
    t0, t1, title, body = scene[0], scene[1], scene[2], scene[3]
    a = min(ease((t - t0) / 0.35), 1.0)
    text(cr, title, 52, 660, 17, tuple(c * a + 1 * (1 - a) for c in INK), cairo.FONT_WEIGHT_BOLD, "left")
    lines = wrap(cr, body, 14, 1170)
    for i, ln in enumerate(lines[:2]):
        text(cr, ln, 52, 683 + i * 17, 14, tuple(c * a + 1 * (1 - a) for c in MUTED), align="left")
    # progress dots
    for i, s in enumerate(SCENES):
        cx = 1232 - (len(SCENES) - 1 - i) * 14
        cr.arc(cx, 656, 4, 0, 2 * math.pi)
        cr.set_source_rgb(*(INK if s is scene else LINE))
        cr.fill()


def main():
    out = sys.argv[1]
    still = None
    fps = FPS
    if "--still" in sys.argv:
        still = float(sys.argv[sys.argv.index("--still") + 1])
    if "--fps" in sys.argv:
        fps = int(sys.argv[sys.argv.index("--fps") + 1])

    static = cairo.ImageSurface(cairo.FORMAT_RGB24, W, H)
    draw_static(cairo.Context(static))
    surf = cairo.ImageSurface(cairo.FORMAT_RGB24, W, H)
    cr = cairo.Context(surf)

    if still is not None:
        draw_frame(cr, static, still)
        surf.write_to_png(out)
        return

    n = int(TOTAL * fps)
    ff = subprocess.Popen([
        "ffmpeg", "-y", "-loglevel", "error", "-f", "rawvideo", "-pix_fmt", "rgb24",
        "-s", f"{W}x{H}", "-r", str(fps), "-i", "-",
        "-filter_complex",
        "split[a][b];[a]palettegen=max_colors=128:stats_mode=full[p];[b][p]paletteuse=dither=none:diff_mode=rectangle",
        "-loop", "0", out,
    ], stdin=subprocess.PIPE)
    stride = surf.get_stride()
    for i in range(n):
        draw_frame(cr, static, i / fps)
        surf.flush()
        buf = bytes(surf.get_data())
        # cairo RGB24 is BGRX little-endian: convert to rgb24
        rgb = bytearray(W * H * 3)
        mv = memoryview(buf)
        for row in range(H):
            line = mv[row * stride: row * stride + W * 4]
            rgb[row * W * 3:(row + 1) * W * 3:3] = line[2::4]
            rgb[row * W * 3 + 1:(row + 1) * W * 3:3] = line[1::4]
            rgb[row * W * 3 + 2:(row + 1) * W * 3:3] = line[0::4]
        ff.stdin.write(rgb)
    ff.stdin.close()
    ff.wait()


if __name__ == "__main__":
    main()
