"""Physical reMarkable 2 UI test helpers. Captures remain in the test's private directory."""
import re
import struct
import subprocess as sp
import time


class Tablet:
    def __init__(self, host):
        self.ssh = ["ssh", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "-oConnectTimeout=8", "--", host]

    def remote(self, command):
        return sp.check_output([*self.ssh, command])

    def text(self, command):
        return self.remote(command).decode().strip()

    def touch(self, points):
        # RM2 touch uses the ARMv7 input_event layout. Raw Y increases toward the top.
        if self.text("cat /sys/class/input/event2/device/name") != "pt_mt":
            raise RuntimeError("Unexpected touch device")
        def event(t, code, value):
            return struct.pack("<iiHHi", 0, 0, t, code, value)
        syn = event(0, 0, 0)
        with sp.Popen([*self.ssh, "echo ready; exec cat > /dev/input/event2"], stdin=sp.PIPE, stdout=sp.PIPE) as proc:
            if proc.stdout.readline().strip() != b"ready": raise RuntimeError("Touch connection did not open")
            def write(frame):
                proc.stdin.write(frame)
                proc.stdin.flush()
            x,y=points[0]
            tracking=1000 + time.monotonic_ns()%30000
            write(event(3,47,0) + event(3,57,tracking) + event(3,53,x) + event(3,54,1871-y)
                  + event(3,48,8) + event(3,58,80) + event(1,330,1) + syn)
            time.sleep(.045)
            for x,y in points[1:]:
                write(event(3,47,0) + event(3,53,x) + event(3,54,1871-y) + syn)
                time.sleep(.024)
            time.sleep(.045)
            write(event(3,47,0) + event(3,57,-1) + event(1,330,0) + syn)
            proc.stdin.close()
            if proc.wait() != 0:
                raise RuntimeError("Touch event failed")

    def snapshot(self, stage, temp, name):
        folder=stage+"/"+name
        self.remote("mkdir -m 700 "+folder+" && echo 'etakeScreenshot:"+folder+",100' > /run/xovi-mb")
        end=time.monotonic()+8
        while time.monotonic()<end:
            time.sleep(0.15)
            png=self.remote("for f in "+folder+"/*.png; do [ ! -f \"$f\" ] || cat \"$f\"; done")
            if png.startswith(b"\x89PNG") and png.endswith(b"IEND\xaeB\x60\x82"):
                dest=temp/(name+".png")
                dest.write_bytes(png)
                return dest
        raise RuntimeError("Could not capture the reference screen")


def find_label(checker, label, png):
    match=sp.run([checker,"find",label,png],capture_output=True,text=True)
    if match.returncode == 2: return None
    match.check_returncode()
    return tuple(map(int,match.stdout.split()))


def has_notebook_toolbar(png):
    rows = sp.check_output(["magick",png,"-crop","1404x128+0+0","+repage","-colorspace","gray",
                            "-threshold","50%","-define","connected-components:verbose=true",
                            "-connected-components","8","null:"],text=True)
    boxes=[]
    for line in rows.splitlines():
        m=re.search(r"(\d+)x(\d+)\+(\d+)\+(\d+)",line)
        if m and "gray(0)" in line:
            w,h,x,y=map(int,m.groups())
            boxes.append((w,h,x+w//2,y+h//2))
    for w,h,x,y in boxes:
        if not (34<=w<=42 and w==h and (x<95 or x>1309)): continue
        if any(12<=i<=21 and i==j and abs(a-x)<=1 and abs(b-y)<=1 for i,j,a,b in boxes):
            return True
    return False

