#!/usr/bin/env python3
"""Press the real Quick Settings tile, compare the captured pixels, and check the receipt."""
import argparse
import queue
import re
import sys
import subprocess as sp
import tempfile
import threading
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--host", default="root@remarkable")
parser.add_argument("--address", default="", help="Override the saved LAN or Tailscale address")
parser.add_argument("--pin", default="", help="Full tablet fingerprint when multiple tablets are paired")
parser.add_argument("--notebook", action="store_true", help="Exercise the notebook gesture, opening Quick sheets from My files when needed")
args = parser.parse_args()
shared = ROOT.parents[1] / "tools/tablet-ui"
sys.path.insert(0, str(shared))
from tablet_ui import Tablet, find_label, has_notebook_toolbar

tablet = Tablet(args.host)
remote, text, touch = tablet.remote, tablet.text, tablet.touch

def screenshot_button(png, checker=None):
    # The native camera control has a Send to PC caption. A second camera tile is optional.
    geometry = sp.check_output(["magick", "identify", "-format", "%w %h", png], text=True)
    width, height = map(int, geometry.split())
    components = sp.check_output(["magick", png, "-colorspace", "gray", "-threshold", "50%",
                                  "-define", "connected-components:verbose=true",
                                  "-connected-components", "8", "null:"], text=True)
    gray = sp.check_output(["magick", png, "-colorspace", "gray", "-depth", "8", "gray:-"])
    circles=[]
    for line in components.splitlines():
        box = re.search(r"(\d+)x(\d+)\+(\d+)\+(\d+)", line)
        if box is None or "gray(0)" not in line: continue
        w,h,x,y = map(int,box.groups())
        if not (75<=w<=120 and abs(w-h)<=3 and x>width/2 and y<height*0.7): continue
        cx,cy=x+w//2,y+h//2
        glyph=bytes(gray[(cy+dy)*width+cx+dx] for dy in range(-20,21) for dx in range(-20,21))
        caption=sum(gray[(y+dy)*width+cx+dx]<100 for dy in range(int(h*.75),int(h*.89)) for dx in range(-21,22))
        circles.append((cx,cy,glyph,caption))
    if checker and circles:
        label = find_label(checker, "Send to PC", png)
        if label:
            for x,y,glyph,caption in circles:
                if abs(label[0]-x) < 50 and 12 <= label[1]-y <= 56:
                    return (x,y)
    for x,y,glyph,caption in circles:
        if caption<30: continue
        for ox,oy,other,blank in circles:
            if (x,y)==(ox,oy) or blank>=caption/2: continue
            if sum(abs(a-b) for a,b in zip(glyph,other))/len(glyph)<12: return (x,y)
    return None

def run(temp, stage):
    swift = ROOT.parents[1]/"apps/rmcsv-native/macos/Clipboard"
    sp.run(["go", "build", "-mod=readonly", "-o", temp/"rmcsv-link", "./cmd/rmcsv-link"], cwd=ROOT, check=True)
    checker = temp/"screen-check"
    peerbin = temp/"peer"
    sp.run(["swiftc", shared/"ScreenCheck.swift", "-o", checker], check=True)
    sp.run(["swiftc", swift/"Clipboard.swift", swift/"Connection.swift",
            swift/"Pairing.swift", ROOT/"tests/ScreenshotPeer.swift", "-o", peerbin], check=True)
    def snapshot(name):
        return tablet.snapshot(stage, temp, name)
    def find(label, png):
        return find_label(checker, label, png)
    def files():
        return set(text("if [ -d /home/root/screenshots ]; then find /home/root/screenshots -print; fi").splitlines())
    before=snapshot("underlying")
    if screenshot_button(before, checker):
        touch([(700,90)])
        time.sleep(.4)
        before=snapshot("underlying-closed")
        if screenshot_button(before, checker): raise RuntimeError("Quick Settings did not dismiss")
    header=temp/"header.png"
    sp.run(["magick",before,"-crop","1404x260+0+0","+repage",header],check=True)
    if find("Press power button",header): raise RuntimeError("Wake the tablet before testing")
    notebook=has_notebook_toolbar(before)
    library=not notebook and find("My files",header) is not None
    if not library and not notebook:
        time.sleep(3)
        before=snapshot("ready-view")
        sp.run(["magick",before,"-crop","1404x260+0+0","+repage",header],check=True)
        notebook=has_notebook_toolbar(before)
        library=not notebook and find("My files",header) is not None
    if not library and not notebook: raise RuntimeError("No confirmed notebook toolbar or My files header")
    if library and args.notebook:
        entry=find("Quick sheets",before)
        if not entry: raise RuntimeError("Open a notebook for the notebook-gesture test")
        touch([entry])
        for attempt in range(4):
            time.sleep(.6)
            before=snapshot("notebook-"+str(attempt))
            notebook=has_notebook_toolbar(before)
            if notebook: break
        if not notebook: raise RuntimeError("The notebook drawing toolbar did not appear")
        library=False
    if library:
        touch([(1335,53)])
    else:
        touch([(1280,y) for y in range(16,390,16)])
    time.sleep(.7)
    panel=snapshot("open-panel")
    button=screenshot_button(panel, checker)
    if not button:
        sp.run([checker,"controls",panel],check=True)
        print("Underlying and post-gesture PNGs identical:", before.read_bytes()==panel.read_bytes(),flush=True)
        raise RuntimeError("Could not locate the Send to PC tile after the native gesture")
    peer=None
    try:
        copied=temp/"copied.png"
        peer=sp.Popen([peerbin,args.address,args.pin,copied],stdin=sp.PIPE,stdout=sp.PIPE,text=True)
        events=queue.Queue()
        def collect():
            for line in peer.stdout: events.put(line.strip())
            events.put("EOF")
        threading.Thread(target=collect,daemon=True).start()
        def wait(prefix, timeout):
            until=time.monotonic()+timeout
            while time.monotonic()<until:
                try: value=events.get(timeout=max(.05,until-time.monotonic()))
                except queue.Empty: break
                if value.startswith(prefix): return value
                if value=="EOF": break
            raise RuntimeError("No PC clipboard "+prefix+" event")
        wait("READY",12)
        prior=files()
        peer.stdin.write("arm\n");peer.stdin.flush()
        wait("ARMED",3)
        touch([button])
        wait("PNG",12)
        time.sleep(.2)
        toast=snapshot("receipt")
        if files()!=prior: raise RuntimeError("Send to PC changed the tablet screenshots folder")
        sp.run([checker,"compare",before,panel,copied],check=True)
        footer=temp/"receipt-footer.png"
        sp.run(["magick",toast,"-gravity","South","-crop","1404x650+0+0","+repage",footer],check=True)
        if not find("copied to PC",footer) and not find("copied to PC",toast):
            raise RuntimeError("Missing visible screenshot confirmation")
        print("PASS: native screenshot tile, closed panel, Mac pasteboard PNG, no tablet file, visible confirmation.")
    finally:
        if peer is not None and peer.poll() is None:
            peer.stdin.write("end\n");peer.stdin.flush()
            try:peer.wait(timeout=5)
            except sp.TimeoutExpired:peer.terminate();peer.wait()

if __name__=="__main__":
    # The paired connection must be free. Never terminate an open document session.
    if sp.run(["pgrep", "-x", "rmcsv-link"], stdout=sp.DEVNULL).returncode != 1:
        raise SystemExit("Turn off Universal Clipboard in rmcsv before running the screenshot fixture.")
    stage=text("umask 077; mktemp -d /run/rmuc-screen-test.XXXXXX")
    if not re.fullmatch(r"/run/rmuc-screen-test\.[A-Za-z0-9]+",stage): raise RuntimeError("Unexpected fixture path")
    try:
        with tempfile.TemporaryDirectory(prefix="rmuc-screen-") as directory:
            run(Path(directory),stage)
    finally:
        remote("rm -rf "+stage)
