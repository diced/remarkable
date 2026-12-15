#!/usr/bin/env python3
"""Isolated real-tablet test. Uses fresh TLS identities, an offscreen process, and a private home directory."""
import sys
import argparse
import base64
import hashlib
import io
import json
import os
from pathlib import Path
import queue
import re
import shlex
import struct
import subprocess as sp
import tarfile
import tempfile
import threading
import time
import uuid
import zlib

root = Path(__file__).resolve().parents[1]
args = argparse.ArgumentParser(description=__doc__)
args.add_argument("--host", default="root@remarkable")
args.add_argument("--address",help="LAN or Tailscale address for the clipboard transport")
args.add_argument("--appkit",action="store_true",help="exercise the native Swift client and private pasteboard")
args.add_argument("--port", type=int, default=48725)
a = args.parse_args()
ssh = ["ssh", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "-oConnectTimeout=6", "--", a.host]

def remote(script, data=None):
    return sp.check_output([*ssh, script], input=data)

def reader(file):
    q = queue.Queue()
    def run():
        try:
            for line in file: q.put(line)
        finally: q.put(None)
    threading.Thread(target=run,daemon=True).start()
    return q

def until(q, predicate, limit=15):
    deadline = time.monotonic()+limit
    while time.monotonic()<deadline:
        data=q.get(timeout=max(.05,deadline-time.monotonic()))
        if data is None: raise RuntimeError("Fixture process closed early")
        if predicate(data): return data
    raise TimeoutError("Fixture timed out")

def image():
    def chunk(kind,data):
        return struct.pack(">I",len(data))+kind+data+struct.pack(">I",zlib.crc32(kind+data))
    scan=(b"\0"+b"\xff\0\0"*3)*2
    return (b"\x89PNG\r\n\x1a\n"+chunk(b"IHDR",struct.pack(">IIBBBBB",3,2,8,2,0,0,0))+
            chunk(b"IDAT",zlib.compress(scan))+chunk(b"IEND",b""))

def packet(kind,data):
    return dict(op="item",kind=kind,id=str(uuid.uuid4()),data=base64.b64encode(data).decode(),
                hash=hashlib.sha256(kind.encode()+b"\0"+data).hexdigest(),expires=int(time.time())+90,manual=True)

def run():
    assert remote("sha256sum /usr/bin/xochitl").split()[0].decode()=="dec257e07b443685a612a058119a88ede6dcba5365b81e265180785851ada6cc"
    path=remote("umask 077; mktemp -d /home/root/.local/share/.rmuc-test.XXXXXX").decode().strip()
    assert re.fullmatch(r"/home/root/.local/share/\.rmuc-test\.[A-Za-z0-9]+",path)
    daemon=f"{path}/rmucd -state {path}/state"
    processes=[]
    try:
        archive=io.BytesIO()
        with tarfile.open(fileobj=archive,mode="w:gz") as tar:
            for name in ["rmucd","native/librmucnative.so","native/qmldir","Access.qml","Host.qml","Settings.qml","NotebookEdge.qml"]:
                tar.add(root/"build/tablet"/name,arcname=name)
            # Exercise the shipping declarations under the tablet's renderer. xochitl embeds ArkControls,
            # so supply its icon palette and a normal-sized button for the isolated Qt window.
            patch=(root/"tablet/ui/rmuc.qmd").read_text()
            buttons=[]
            for name in ("rmucSendSelection","rmucSelectionBackground"):
                marker=patch.index("id: "+name)
                start=patch.rindex("ArkControls.ContextualMenu.Button {",0,marker)
                end=patch.index("\n                }",marker)+len("\n                }")
                buttons.append(patch[start:end].replace("ArkControls.ContextualMenu.Button {","MenuButton {",1))
            fixture = """import QtQuick
import QtQuick.Controls.Basic as C
import "native" 1.0 as Native
Window {
    id: selectionRoot
    width: 144; height: 72; visible: true
    property bool hideCopyAction: false
    signal rmucCopyFinished()
    function rmucExport(manual) { return false }
    QtObject { id: tools; property int type: 0 }
    Item { id: rmucSelection; property var item: rmucSelection; readonly property var link: Native.Link }
    component MenuButton: C.Button {
        property string iconSource
        property int type
        property var tokens: ({content: {icon: {idle: {fill: "black"}}}})
        implicitWidth: 64; implicitHeight: 64
        state: "idle"
        background: Rectangle { color: "white" }
        x: objectName === "rmucBackground" ? 72 : 0
    }
    readonly property bool singleSlot: rmucSelectionBackground.width === rmucSendSelection.width &&
                                      rmucSelectionBackground.height === rmucSendSelection.height
    readonly property string caption: rmucBackgroundCaption.text
    property var pixels
    property rect swatch
    property rect labelBounds
    signal sampled()
    function sample() {
        pixels = null
        swatch = rmucBackgroundSwatch.mapToItem(rmucSelectionBackground, 0, 0, rmucBackgroundSwatch.width, rmucBackgroundSwatch.height)
        labelBounds = rmucBackgroundCaption.mapToItem(rmucSelectionBackground, 0, 0, rmucBackgroundCaption.width, rmucBackgroundCaption.height)
        rmucSelectionBackground.grabToImage(result => { pixels = result.image; sampled() })
    }
""" + "\n".join(buttons) + "\n}\n"
            blob = fixture.encode()
            info = tarfile.TarInfo("SelectionButtons.qml")
            info.size = len(blob)
            tar.addfile(info, io.BytesIO(blob))
            tar.add(root/"build/qtprobe",arcname="qtprobe")
        remote(f"umask 077; tar -xzf - -C {path}",archive.getvalue())
        with tempfile.TemporaryDirectory() as temp:
            d=Path(temp)
            helper=d/"rmcsv-link"
            state=d/"desktop"
            address=a.address or a.host.rsplit("@",1)[-1]
            if sys.platform == "darwin":
                sp.run(["sh", root.parents[1]/"apps/rmcsv-native/scripts/build-macos-link.sh", helper],check=True)
            else:
                sp.run(["go","build","-o",helper,"./cmd/rmcsv-link"],cwd=root,check=True)
            def client(op, directory, fingerprint=None):
                command=[helper,op,"--state",directory,"--host",address,"--port",str(a.port)]
                if fingerprint is not None:
                    command.extend(["--pin",fingerprint])
                return command
            probe_cmd = [*ssh, f"cd {path}; ulimit -c 0; echo $$ > probe.pid; export QT_QPA_PLATFORM=offscreen QT_QUICK_BACKEND=software QML_DISABLE_DISK_CACHE=1 XDG_RUNTIME_DIR={path}/run RMUC_GUI_SOCKET={path}/run/ui; exec ./qtprobe {path}/Access.qml"]
            def start_probe(enroll=False):
                command=probe_cmd.copy()
                if enroll:
                    command[-1]+=" --enroll"
                proc=sp.Popen(command,stdin=sp.PIPE,stdout=sp.PIPE)
                processes.append(proc)
                return proc, reader(proc.stdout)
            def start_service():
                proc=sp.Popen([*ssh,f"exec 7<{path}/Access.qml; echo $$ > {path}/service.pid; exec {daemon} -bonjour=false -socket {path}/run/ui -listen :{a.port} serve"])
                processes.append(proc)
                remote(f"for i in 1 2 3 4 5; do [ ! -S {path}/run/ui ] || exit 0; sleep 1; done; exit 1")
                remote(f'pid=$(cat {path}/service.pid); for f in /proc/$pid/fd/*; do [ "$(readlink "$f")" != "{path}/Access.qml" ] || exit 1; done')
                return proc
            remote(f"mkdir -m 700 {path}/run")
            probe, marks=start_probe(enroll=True)
            until(marks,lambda b:b.strip()==b"WAITING")
            # RM2 exposes per-process CPU ticks at the kernel's AT_CLKTCK rate.
            raw=remote(f"pid=$(cat {path}/probe.pid); awk '{{print $14+$15}}' /proc/$pid/stat; sleep 2; awk '{{print $14+$15}}' /proc/$pid/stat")
            start_ticks,end_ticks=map(int,raw.split())
            aux=dict(struct.iter_unpack("<II",remote(f"cat /proc/$(cat {path}/probe.pid)/auxv")))
            if (end_ticks-start_ticks)/aux[17] > 0.15:
                raise RuntimeError("Tablet extension spun while the service was absent")
            p=start_service()
            until(marks,lambda b:b.strip()==b"READY")
            until(marks,lambda b:b.strip()==b"PAIRING_OPEN")
            enrollment=sp.Popen(client("pair",state),stdin=sp.PIPE,stdout=sp.PIPE)
            processes.append(enrollment)
            replies=reader(enrollment.stdout)
            verify=json.loads(until(replies,lambda b:True))
            tablet_code=until(marks,lambda b:b.startswith(b"VERIFY ")).split()[1].decode()
            code=verify.get("code")
            pin=verify.get("pin")
            if verify.get("op")!="verify" or not re.fullmatch(r"[0-9]{8}",code or "") or code!=tablet_code:
                raise RuntimeError("Pairing codes did not match")
            if not re.fullmatch(r"[0-9a-f]{64}",pin or ""):
                raise RuntimeError("Invalid tablet certificate fingerprint")
            probe.stdin.write(code.encode()+b"\n")
            probe.stdin.flush()
            enrollment.stdin.write(b'{"op":"confirm"}\n')
            enrollment.stdin.flush()
            result=json.loads(until(replies,lambda b:True))
            if result!={"op":"paired","pin":pin} or enrollment.wait(timeout=5)!=0:
                raise RuntimeError("Enrollment did not complete")

            # A separate enrollment attempt creates another identity in its own directory.
            other=d/"other"
            assert sp.run(client("pair",other),input=b"",capture_output=True,timeout=18).returncode!=0
            assert (other/"identity.pem").is_file()
            assert sp.run(client("sync",other,pin),input=b"",capture_output=True,timeout=18).returncode!=0
            wrong_pin=("0" if pin[0]!="0" else "1")+pin[1:]
            assert sp.run(client("sync",state,wrong_pin),input=b"",capture_output=True,timeout=18).returncode!=0
            if a.appkit:
                swift=root.parents[1]/"apps/rmcsv-native/macos/Clipboard"
                sources=[swift/"Clipboard.swift",swift/"Pairing.swift",swift/"Connection.swift"]
                binary=d/"MacHardware"
                sp.run(["swiftc",*sources,root/"tests/MacHardware.swift","-o",binary],check=True)
                sp.run([binary,state,address,str(a.port),pin],check=True,timeout=50)
                until(marks,lambda b:b.strip()==b"PAUSE_OK")
                if probe.wait(timeout=5)!=0: raise RuntimeError("Offscreen Qt did not exit cleanly")
                second, second_marks=start_probe()
                until(second_marks,lambda b:b.strip()==b"READY")
                scheduler=d/"MacScheduler"
                sp.run(["swiftc", *sorted(swift.glob("*.swift")), root/"tests/MacScheduler.swift",
                        "-o", scheduler], check=True)
                app=sp.Popen([scheduler,state,address,str(a.port),pin],stdout=sp.PIPE)
                processes.append(app)
                stages=reader(app.stdout)
                until(stages,lambda b:b.strip()==b"STOP_FIXTURE",25)
                remote(f'pid=$(cat {path}/service.pid); test "$(readlink /proc/$pid/exe)" = "{path}/rmucd" && kill "$pid"')
                p.wait(timeout=5)
                until(stages,lambda b:b.strip()==b"EXPIRED",22)
                start_service()
                until(stages,lambda b:b.strip()==b"PASS",55)
                if app.wait(timeout=5)!=0: raise RuntimeError("Clipboard controller test failed")
                # Unpair while authenticated. The existing transport must close.
                c=sp.Popen(client("sync",state,pin),stdin=sp.PIPE,stdout=sp.PIPE,stderr=sp.DEVNULL)
                processes.append(c)
                until(reader(c.stdout),lambda b:json.loads(b).get("op")=="state")
                sp.run(client("unpair",state,pin),timeout=18,check=True)
                c.wait(timeout=3)
                print("PASS: bounded Qt retries, live pairing and revocation, automatic copy, offline expiry, service restart and Mac wake recovery.")
                return
            c=sp.Popen(client("sync",state,pin),stdin=sp.PIPE,stdout=sp.PIPE,stderr=sp.DEVNULL)
            processes.append(c);msg=reader(c.stdout)
            def send(obj):
                c.stdin.write(json.dumps(obj).encode()+b"\n");c.stdin.flush()
            def event(op, **fields):
                return json.loads(until(msg,lambda b: (lambda m:m.get("op")==op and all(m.get(k)==v for k,v in fields.items()))(json.loads(b))))
            assert event("state")["auto"] is False
            send(dict(op="settings",auto=True))
            event("state",auto=True)
            send(packet("text","rmuc-Qt-✓".encode()))
            until(marks,lambda b:b.strip()==b"TEXT_OK")
            out=event("item",kind="text")
            assert base64.b64decode(out["data"])==b"rmuc-field-return"
            send(packet("png",image()))
            until(marks,lambda b:b.strip()==b"IMAGE_OK")
            out=event("item",kind="png")
            png=base64.b64decode(out["data"]); assert struct.unpack_from(">II",png,16)==(2,3)
            send(dict(op="ack",id=out["id"]))
            until(marks,lambda b:b.strip()==b"ACK_OK")
            transparent=event("item",kind="png")
            assert transparent["hash"] != out["hash"]
            send(dict(op="ack",id=transparent["id"]))
            until(marks,lambda b:b.strip()==b"PAUSE_OK")
            assert probe.wait(timeout=5)==0
            sp.run(client("unpair",state,pin),timeout=18,check=True)
            c.wait(timeout=5)
            print("PASS: pinned TLS, two-device enrollment, unpaired certificate and wrong pin rejection, Qt Quick field paste/copy, PNG insertion dispatch, selection PNG return, pause.")
    finally:
        remote(f"""set -eu
for entry in service:rmucd probe:qtprobe; do
    name=${{entry%:*}}; exe=${{entry#*:}}
    if [ -f {path}/$name.pid ]; then
        pid=$(cat {path}/$name.pid)
        if [ "$(readlink /proc/$pid/exe || true)" = "{path}/$exe" ]; then kill "$pid" || true; fi
    fi
done
rm -rf {path}
""")
        for p in processes:
            if p.poll() is None: p.terminate()
            try:p.wait(timeout=3)
            except sp.TimeoutExpired:p.kill();p.wait()
if __name__=="__main__": run()
