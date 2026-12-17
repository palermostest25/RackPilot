import socket, subprocess, sys, time, secrets, os
os.chdir(os.path.dirname(os.path.abspath(__file__)))
log = open("vmrun.log", "w")
def boot():
    if os.path.exists("console"): os.remove("console")
    q = subprocess.Popen(["bash", "qemu.sh"])
    for _ in range(100):
        if os.path.exists("console"): break
        time.sleep(0.2)
    s = socket.socket(socket.AF_UNIX); s.connect("console"); s.settimeout(900)
    return q, s
def until(s, marks, send=None):
    if send: s.sendall(send.encode() + b"\r")
    b = b""
    while True:
        c = s.recv(4096)
        if not c: raise SystemExit("console closed")
        log.write(c.decode(errors="replace")); log.flush()
        b += c
        for m in marks:
            if m.encode() in b: return m, b
PW = secrets.token_urlsafe(18)
def login(s):
    pw = PW
    s.sendall(b"\r")
    while True:
        m, b = until(s, ["root password", "login:", "Password:", "password:", "again", "empty to skip", "Press any key", ":~#"])
        if m == "login:": s.sendall(b"root\r")
        elif m in ("empty to skip", "Press any key"): time.sleep(.5); s.sendall(b"\r")
        elif m == ":~#": return
        else: time.sleep(.5); s.sendall(pw.encode() + b"\r")
def run(s, step, timeout=900):
    s.settimeout(timeout)
    cmd = "mkdir -p /share; mountpoint -q /share || mount -t 9p -o trans=virtio,version=9p2000.L rp /share; bash /share/vmtest.sh %s </dev/null 2>&1 | grep -E 'VM(PASS|FAIL|INFO)|VMSTEP|Error|RackPilot:' ; echo END-\"\"%s" % (step, step)
    _, b = until(s, ["END-%s\r\n" % step, "END-%s\n" % step], cmd)
    for line in b.decode(errors="replace").splitlines():
        if line.startswith(("VMPASS", "VMFAIL", "VMINFO", "VMSTEP", "RackPilot:")): print(step, line, flush=True)
def reboot(s):
    s.sendall(b"systemctl reboot\r"); time.sleep(3)
    until(s, ["Linux version", "Booting"])
    login(s)
q, s = boot(); login(s)
run(s, "prep"); reboot(s)
run(s, "install"); reboot(s)
for st in ["after-reboot", "crash", "missing-mount", "upgrade", "uninstall"]: run(s, st)
print("DRIVER-DONE", flush=True)
s.sendall(b"poweroff\r")
try: q.wait(timeout=120)
except subprocess.TimeoutExpired: q.kill(); q.wait()
