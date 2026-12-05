#!/usr/bin/env python3
"""`qga.py settime` sets the guest clock to the host clock (#24).

Dockur starts QEMU with the hardware clock at UTC, and a reused Windows disk
reads it in its own zone, so the guest ran hours off and the layer gate
rejected the deployer's evidence. The harness sets the guest clock from the
host with guest-set-time; the value must be nanoseconds since the epoch.

Run: python3 tests/unit/test_qga_settime.py
"""

import importlib.util
import pathlib
import sys
import time

HERE = pathlib.Path(__file__).resolve().parent
QGA = HERE.parent / "e2e" / "qga.py"

spec = importlib.util.spec_from_file_location("qga", QGA)
qga = importlib.util.module_from_spec(spec)
spec.loader.exec_module(qga)

calls = []


class FakeAgent:
    def __init__(self, *_args, **_kwargs):
        pass

    def request(self, execute, arguments=None):
        calls.append((execute, arguments))
        return {}

    def close(self):
        pass


def main():
    qga.GuestAgent = FakeAgent
    before = time.time_ns()
    sys.argv = ["qga.py", "settime"]
    code = qga.main()
    after = time.time_ns()
    assert code == 0, code
    sent = [args for name, args in calls if name == "guest-set-time"]
    assert len(sent) == 1, calls
    assert before <= sent[0]["time"] <= after, sent
    print("ok: settime sends guest-set-time with the host clock in nanoseconds")


if __name__ == "__main__":
    main()
