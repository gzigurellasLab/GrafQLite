#!/usr/bin/env python3
"""Checks what a database holds after the kernel refused a call or lost power.

usage: kernel_failures.py <binary of ./kernel>

errors  Each system call that writes fails once, or from that call on.
power   The run ends at each system call. What fsync did not confirm is there,
        is missing, or is there in part.
In both, every confirmed change must be there, a refused one must not, and the
database must open and accept writes.
"""
import os
import re
import shutil
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor

DATABASES = ["a.gqlite", "a.db"]
CALLS = {
    "fsync": "EIO",
    "pwrite64": "ENOSPC",
    "write": "ENOSPC",
    "ftruncate": "EIO",
    "renameat": "EIO",
    "openat": "EMFILE",
}
PAGE = 4096


def run(arguments, directory):
    result = subprocess.run(arguments, cwd=directory, capture_output=True, text=True, errors="replace")
    return result.stdout, result.stderr, result.returncode


def problems(binary, directory, name, output, refused_can_remain):
    """Compares the output of a writer with what the database holds."""
    outcome = {}
    for line in output.splitlines():
        words = line.split()
        if words[0] in ("ok", "failed") and words[1] in ("node", "index", "constraint"):
            outcome[words[1], words[2]] = words[0]
    held, errors, code = run([binary, "check", name], directory)
    if code != 0:
        return [(held + errors).strip()[-300:]]
    has = {tuple(line.split()[1:]) for line in held.splitlines()}
    found = [f"lost {' '.join(key)}" for key, value in outcome.items() if value == "ok" and key not in has]
    if not refused_can_remain:
        found += [f"kept the refused {' '.join(key)}" for key, value in outcome.items() if value == "failed" and key in has]
    return found


def errors(binary, name):
    def fail(call, code, mode, number, after):
        """Returns the problems, or None if there is no such call."""
        with tempfile.TemporaryDirectory() as directory:
            inject = f"inject={call}:error={code}:when={number}{after}"
            output, trace, _ = run(["strace", "-qq", "-e", "signal=none", "-e", f"trace={call}", "-e", inject, binary, mode, name], directory)
            if "INJECTED" not in trace:
                return None
            if call == "openat" and name not in trace.split("INJECTED")[0].splitlines()[-1]:
                return []  # a library
            place = f"{call} {code} at {number}{after}, {mode}"
            return [f"{place}: {problem}" for problem in problems(binary, directory, name, output, after == "+")]

    def series(arguments):
        call, code, mode, after = arguments
        found, number = [], 1
        while (result := fail(call, code, mode, number, after)) is not None:
            found.append(result)
            number += 1
        return found

    kinds = [(call, code, mode, after) for call, code in CALLS.items() for mode, after in (("write", ""), ("write-until-failure", ""), ("write", "+"))]
    with ThreadPoolExecutor(os.cpu_count()) as pool:
        results = [result for found in pool.map(series, kinds) for result in found]
    return len(results), [problem for result in results for problem in result]


CALL = re.compile(r"^(?:\[pid +\d+\] )?(\w+)\((.*)\) += (-?\d+)")
TEXT = re.compile(r'"((?:[^"\\]|\\.)*)"')


def text(argument):
    return argument.encode("latin-1").decode("unicode_escape").encode("latin-1")


class Disk:
    """The files of a run: what the program sees, and what fsync confirmed."""

    def __init__(self):
        self.files = {}  # number -> [content, confirmed content]
        self.names, self.confirmed = {}, {}
        self.open = {}

    def apply(self, call, arguments, result):
        strings = [text(s) for s in TEXT.findall(arguments)]
        first = arguments.split(",")[0]
        if call == "openat":
            path = os.path.normpath(strings[0].decode())
            if "O_CREAT" in arguments and path not in self.names:
                self.names[path] = len(self.files)
                self.files[len(self.files)] = [b"", b""]
            self.open[result] = [path, self.names.get(path), 0]
            if "O_TRUNC" in arguments:
                self.files[self.names[path]][0] = b""
            if "O_APPEND" in arguments:
                self.open[result][2] = None
        elif call in ("write", "pwrite64") and int(first) in self.open:
            handle = self.open[int(first)]
            file = self.files[handle[1]]
            offset = int(arguments.rsplit(",", 1)[1]) if call == "pwrite64" else handle[2]
            if offset is None:
                offset = len(file[0])
            data = strings[0][:result]
            file[0] = file[0][:offset].ljust(offset, b"\0") + data + file[0][offset + len(data):]
            if call == "write" and handle[2] is not None:
                handle[2] += len(data)
        elif call == "lseek" and int(first) in self.open and self.open[int(first)][2] is not None:
            self.open[int(first)][2] = result
        elif call == "ftruncate":
            file = self.files[self.open[int(first)][1]]
            size = int(arguments.split(",")[1])
            file[0] = file[0][:size].ljust(size, b"\0")
        elif call == "fsync":
            path, number, _ = self.open[int(first)]
            if number is not None:
                self.files[number][1] = self.files[number][0]
            else:  # a directory confirms the names in it
                inside = lambda name: (os.path.dirname(name) or ".") == path
                self.confirmed = {k: v for k, v in self.confirmed.items() if not inside(k)}
                self.confirmed.update({k: v for k, v in self.names.items() if inside(k)})
        elif call == "close":
            self.open.pop(int(first), None)
        elif call == "mkdirat":
            self.names[os.path.normpath(strings[0].decode())] = None
        elif call == "renameat":
            old, new = (os.path.normpath(s.decode()) for s in strings)
            self.names[new] = self.names.pop(old)
        elif call == "unlinkat":
            self.names.pop(os.path.normpath(strings[0].decode()), None)

    def states(self):
        """What a disk can hold after a loss of power now."""
        contents = {
            "nothing unconfirmed": lambda now, sure: sure,
            "everything": lambda now, sure: now,
            "the size, not the data": lambda now, sure: sure[:len(now)].ljust(len(now), b"\0"),
            "the first half": lambda now, sure: now[:(len(sure) + len(now)) // 2] if len(now) > len(sure) else now,
            "the first page": lambda now, sure: pages(now, sure, lambda i: i == 0),
            "all but the first page": lambda now, sure: pages(now, sure, lambda i: i > 0),
        }
        for names_kind, names in (("confirmed names", self.confirmed), ("new names", self.names)):
            for kind, content in contents.items():
                yield f"{kind}, {names_kind}", {path: None if number is None else content(*self.files[number]) for path, number in names.items()}


def pages(now, sure, keep):
    """The pages that changed after the last fsync: keep tells which arrived."""
    result, changed = bytearray(sure[:len(now)].ljust(len(now), b"\0")), 0
    for start in range(0, len(now), PAGE):
        if result[start:start + PAGE] != now[start:start + PAGE]:
            if keep(changed):
                result[start:start + PAGE] = now[start:start + PAGE]
            changed += 1
    return bytes(result)


def power(binary, name):
    with tempfile.TemporaryDirectory() as directory:
        calls = "openat,write,pwrite64,lseek,ftruncate,fsync,close,mkdirat,renameat,unlinkat"
        _, trace, _ = run(["strace", "-qq", "-e", "signal=none", "-xx", "-s", "10000000", "-e", f"trace={calls}", binary, "write", name], directory)
    disk, confirmed, cases, seen = Disk(), "", [], set()
    started = False
    for line in trace.splitlines():
        match = CALL.match(line)
        if not match or int(match[3]) < 0:
            continue
        call, arguments, result = match[1], match[2], int(match[3])
        if call == "write" and arguments.startswith("1,"):
            confirmed += text(TEXT.findall(arguments)[0]).decode()
            continue
        if not started:  # the first call on a relative path
            started = call in ("openat", "mkdirat") and not text(TEXT.findall(arguments)[0]).startswith(b"/")
        if not started:
            continue
        disk.apply(call, arguments, result)
        for kind, files in disk.states():
            key = (confirmed, tuple(sorted(files.items(), key=lambda item: item[0])))
            if confirmed and key not in seen:
                seen.add(key)
                step = confirmed.splitlines()[-1]
                cases.append((f"after {step}, in {call}: {kind}", confirmed, files))

    def check(case):
        place, confirmed, files = case
        with tempfile.TemporaryDirectory() as directory:
            for path, content in sorted(files.items()):
                target = os.path.join(directory, path)
                if not os.path.isdir(os.path.dirname(target)):
                    continue  # its directory is gone
                if content is None:
                    os.mkdir(target)
                    continue
                with open(target, "wb") as file:
                    file.write(content)
            return [f"{place}: {problem}" for problem in problems(binary, directory, name, confirmed, True)]

    with ThreadPoolExecutor(os.cpu_count()) as pool:
        return len(cases), [problem for found in pool.map(check, cases) for problem in found]


if __name__ == "__main__":
    binary = os.path.abspath(sys.argv[1])
    failed = False
    for name in DATABASES:
        for check in (power, errors):
            checked, bad = check(binary, name)
            print(f"{name}: {check.__name__}: {checked} runs, {len(bad)} problems")
            for problem in bad[:40]:
                print("  " + problem)
            failed = failed or bool(bad) or checked == 0
    sys.exit(failed)
