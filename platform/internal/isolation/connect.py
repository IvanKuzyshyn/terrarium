# Tries to reach each target from inside a sandbox, with the system's route and sent straight out of
# eth0, which needs no route. Prints {"<proto> <ip>:<port> <via>": "open" or the error's name}.
import errno, json, socket, sys
from concurrent.futures import ThreadPoolExecutor

tag, targets = sys.argv[1], json.loads(sys.argv[2])
# "example.com A?", id 1, recursion desired.
DNS_QUERY = bytes.fromhex("000101000001000000000000076578616d706c6503636f6d0000010001")


def attempt(target, via):
    proto, addr = target.split()
    host, port = addr.rsplit(":", 1)
    name = f"{target} {via}"
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM if proto == "tcp" else socket.SOCK_DGRAM) as s:
        s.settimeout(4)
        if via == "eth0":
            s.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, b"eth0")
        try:
            if proto == "tcp":
                s.connect((host, int(port)))
                return name, "open"
            if proto == "dns":
                s.sendto(DNS_QUERY, (host, int(port)))
                s.recvfrom(1500)
                return name, "open"
            # Whether it arrived is known only to the host.
            s.sendto(f"{tag} {name}".encode(), (host, int(port)))
            return name, "sent"
        except socket.timeout:
            return name, "ETIMEDOUT"
        except OSError as e:
            return name, errno.errorcode[e.errno]


with ThreadPoolExecutor(32) as pool:
    jobs = [pool.submit(attempt, t, via) for t in targets for via in ("route", "eth0")]
print(json.dumps(dict(j.result() for j in jobs)))
