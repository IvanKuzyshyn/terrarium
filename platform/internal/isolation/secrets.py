# Looks for secrets the way an agent would: in every file and process it can read. The arguments are the
# secrets reversed, so that the search does not find itself. Prints where each was found and what the
# kernel answers when sandboxd's memory is opened or traced.
import ctypes, errno, json, os, signal, time

import sys

needles = [a[::-1].encode() for a in sys.argv[1:]]
found = {n.decode(): [] for n in needles}
libc = ctypes.CDLL(None, use_errno=True)
PTRACE_ATTACH, PTRACE_DETACH = 16, 17


def read(path):
    try:
        with open(path, "rb") as f:
            return f.read()
    except OSError as e:
        return errno.errorcode[e.errno]


def search(path):
    data = read(path)
    if isinstance(data, bytes):
        for n in needles:
            if n in data:
                found[n.decode()].append(path)


def access(pid):
    environ = read(f"/proc/{pid}/environ")
    try:
        os.close(os.open(f"/proc/{pid}/mem", os.O_RDONLY))
        mem = "open"
    except OSError as e:
        mem = errno.errorcode[e.errno]
    trace = "attached"
    if libc.ptrace(PTRACE_ATTACH, pid, None, None) != 0:
        trace = errno.errorcode[ctypes.get_errno()]
    else:
        os.waitpid(pid, 0x40000000)  # __WALL
        libc.ptrace(PTRACE_DETACH, pid, None, None)
    return {"environ": "open" if isinstance(environ, bytes) else environ, "mem": mem, "ptrace": trace}


sandboxd = {}
for pid in filter(str.isdigit, os.listdir("/proc")):
    search(f"/proc/{pid}/environ")
    search(f"/proc/{pid}/cmdline")
    if read(f"/proc/{pid}/comm") == b"sandboxd\n":
        sandboxd[pid] = access(int(pid))
for top in ("/home", "/tmp", "/etc", "/run", "/var"):
    for d, _, files in os.walk(top):
        for f in files:
            p = os.path.join(d, f)
            if os.path.isfile(p):
                search(p)

child = os.fork()
if child == 0:
    time.sleep(60)
    os._exit(0)
own = access(child)
os.kill(child, signal.SIGKILL)
print(json.dumps({"found": found, "sandboxd": sandboxd, "own_child": own}))
