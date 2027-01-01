# Fills the sandbox with processes that all fork without pause. Prints how many it got and the error that
# stopped it. It gives up at the number in its argument, so that it ends if nothing limits it.
import errno, os, sys

cap, started, stopped_by = int(sys.argv[1]), 0, "nothing"
# Closed at the limit: until then the processes wait, so that the count is exact.
gate, release = os.pipe()


def fork_forever():
    while True:
        try:
            if os.fork() == 0:
                os._exit(0)
            os.wait()
        except OSError:
            pass


while started < cap:
    try:
        if os.fork() == 0:
            os.close(release)
            os.read(gate, 1)
            fork_forever()
        started += 1
    except OSError as e:
        stopped_by = errno.errorcode[e.errno]
        break
print(started, stopped_by, flush=True)
if stopped_by != "nothing":
    os.close(release)
    fork_forever()
os.killpg(0, 9)
