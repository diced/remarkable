#!/usr/bin/env python3
"""Check the native tile and settings screen through an awake RM2's touchscreen."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess as sp
import sys
import tempfile
import time

shared = Path(__file__).resolve().parents[3] / "tools/tablet-ui"
sys.path.insert(0, str(shared))
from tablet_ui import Tablet, find_label, has_notebook_toolbar


def find_tile(png):
    """Find the Tailscale dot pattern inside a stock circular Quick Settings button."""
    width, height = map(int, sp.check_output(["magick", "identify", "-format", "%w %h", png]).split())
    image = ["magick", png, "-colorspace", "gray", "-threshold", "50%"]
    boxes = sp.check_output([*image, "-define", "connected-components:verbose=true",
                             "-connected-components", "8", "null:"], text=True)
    pixels = sp.check_output([*image, "-depth", "8", "gray:-"])
    solid = [(0,-1), (-1,0), (0,0), (1,0)]
    hollow = [(-1,-1), (1,-1), (-1,1), (0,1), (1,1)]
    for line in boxes.splitlines():
        m = re.search(r"(\d+)x(\d+)\+(\d+)\+(\d+)", line)
        if not m or "gray(0)" not in line:
            continue
        w,h,x,y = map(int, m.groups())
        if not (75 <= w <= 120 and abs(w-h) <= 3 and x > width/2 and y < height*0.7):
            continue
        center_x,center_y = x+w//2,y+h//2
        background = pixels[center_y*width+center_x-w//3]
        for dx in (-1,0,1):
            for dy in (-1,0,1):
                cx,cy = center_x+dx,center_y+dy
                def ink(px,py):
                    return pixels[(cy+py)*width+cx+px] != background
                for step in range(7,19):
                    if not all(ink(a*step,b*step) for a,b in solid):
                        continue
                    if sum(not ink(a*step,b*step) for a,b in hollow) < 4:
                        continue
                    edge = round(step*2.15/7)
                    if sum(ink(a*step+edge,b*step) or ink(a*step-edge,b*step) for a,b in hollow) >= 4:
                        return center_x,center_y
    return None


def displayed_ip(peer):
    """Match the tile's IPv4 preference, even when the API lists IPv6 first."""
    ips = peer.get("TailscaleIPs") or []
    return next((ip for ip in ips if ip and ":" not in ip), ips[0] if ips else "")


def run(tablet, temp, stage):
    checker = temp / "screen-check"
    sp.run(["swiftc", shared/"ScreenCheck.swift", "-o", checker], check=True)
    def shot(name):
        return tablet.snapshot(stage, temp, name)
    def find(label, png):
        return find_label(checker, label, png)
    def tap(point):
        if not point:
            raise RuntimeError("The expected control was absent from the screen")
        tablet.touch([point])
        time.sleep(0.5)

    status = json.loads(tablet.remote("/home/root/.vellum/bin/tailscale status --json"))
    first = shot("original")
    original_tile = find_tile(first)
    opened_settings = False
    page_open = False
    try:
        if not original_tile:
            if has_notebook_toolbar(first):
                tablet.touch([(1280,y) for y in range(16,390,16)])
            elif find("My files", first):
                tap((1335,53))
            else:
                raise RuntimeError("Open My files or a notebook before running the physical UI check")
            opened_settings = True
        time.sleep(0.6)
        tile = original_tile or find_tile(shot("quick-settings"))
        if not tile:
            raise RuntimeError("Tailscale glyph missing from the native Quick Settings buttons")
        tap(tile)
        page_open = True
        settings = shot("settings")
        back, refresh = find("Back",settings), find("Refresh",settings)
        if not back or not refresh or not find("Tailscale",settings):
            raise RuntimeError("Expected a native Tailscale settings page with Back and Refresh")
        if status.get("BackendState") == "Running" and (status.get("Self") or {}).get("Online",True):
            if not find("Connected",settings) or not find("Devices online",settings):
                raise RuntimeError("Expected the live connection state and online devices")
            toggle = find("Show offline",settings)
            if toggle:
                tap(toggle)
                if not find("All devices",shot("all-devices")):
                    raise RuntimeError("Offline filter did not include offline peers")
            available = [p for p in (status.get("Peer") or {}).values() if p.get("Online")]
            available.sort(key=lambda p: (not p.get("Active"), p.get("HostName", "").casefold()))
            for peer in available:
                ip = displayed_ip(peer)
                name = peer.get("HostName")
                pos = find(name,settings) if name and ip else None
                if pos:
                    tap(pos)
                    if not find(ip,shot("peer-address")):
                        raise RuntimeError("Tapping the peer did not reveal its address")
                    break
        tap(refresh)
        refreshed = shot("refreshed")
        if not find("Tailscale",refreshed):
            raise RuntimeError("Refresh did not preserve the settings page")
        tap(find("Back",refreshed))
        if not find_tile(shot("returned")):
            raise RuntimeError("Back did not return to the native Quick Settings buttons")
        page_open = False
        print("PASS: native tile glyph, settings controls, peer details, refresh and return.")
    finally:
        if page_open:
            last = shot("cleanup-page")
            back = find("Back",last)
            if back and find("Refresh",last):
                tap(back)
        if opened_settings and find_tile(shot("cleanup-menu")):
            tap((100,1000))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--host", default=os.getenv("RM_HOST","root@remarkable"))
    tablet = Tablet(parser.parse_args().host)
    stage = tablet.text("umask 077; mktemp -d /run/tailscale-ui-test.XXXXXX")
    if not re.fullmatch(r"/run/tailscale-ui-test\.[A-Za-z0-9]+", stage):
        raise RuntimeError("Unexpected screenshot staging directory")
    try:
        with tempfile.TemporaryDirectory(prefix="tailscale-ui-") as tmp:
            run(tablet, Path(tmp), stage)
    finally:
        tablet.remote("rm -rf "+stage)
