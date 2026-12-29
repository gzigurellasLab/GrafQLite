"""A small Bolt 5.0 client that sends single messages.

The official drivers hide the message flow. This client shows it, so that the
order and the metadata of the server's answers can be compared.
"""

import socket
import struct
from urllib.parse import urlparse

HELLO, GOODBYE, RESET, RUN = 0x01, 0x02, 0x0F, 0x10
BEGIN, COMMIT, ROLLBACK, DISCARD, PULL = 0x11, 0x12, 0x13, 0x2F, 0x3F
ANSWERS = {0x70: "SUCCESS", 0x71: "RECORD", 0x7E: "IGNORED", 0x7F: "FAILURE"}


def _size(value, tiny, wide):
    if tiny is not None and value < 16:
        return bytes([tiny + value])
    for marker, form, limit in zip(wide, (">B", ">H", ">I"), (1 << 8, 1 << 16, 1 << 32)):
        if marker is not None and value < limit:
            return bytes([marker]) + struct.pack(form, value)
    raise ValueError(value)


def pack(value):
    if value is None:
        return b"\xc0"
    if isinstance(value, bool):
        return b"\xc3" if value else b"\xc2"
    if isinstance(value, int):
        if -16 <= value < 128:
            return struct.pack(">b", value)
        return b"\xcb" + struct.pack(">q", value)
    if isinstance(value, float):
        return b"\xc1" + struct.pack(">d", value)
    if isinstance(value, str):
        data = value.encode()
        return _size(len(data), 0x80, (0xD0, 0xD1, 0xD2)) + data
    if isinstance(value, list):
        return _size(len(value), 0x90, (0xD4, 0xD5, 0xD6)) + b"".join(map(pack, value))
    if isinstance(value, dict):
        items = b"".join(pack(key) + pack(item) for key, item in value.items())
        return _size(len(value), 0xA0, (0xD8, 0xD9, 0xDA)) + items
    raise TypeError(type(value))


class _Reader:
    def __init__(self, data):
        self.data, self.at = data, 0

    def take(self, form):
        value = struct.unpack_from(form, self.data, self.at)[0]
        self.at += struct.calcsize(form)
        return value

    def raw(self, size):
        self.at += size
        return self.data[self.at - size : self.at]

    def value(self):
        marker = self.take(">B")
        if marker < 0x80 or marker >= 0xF0:
            return marker if marker < 0x80 else marker - 256
        simple = {0xC0: None, 0xC2: False, 0xC3: True}
        if marker in simple:
            return simple[marker]
        numbers = {0xC1: ">d", 0xC8: ">b", 0xC9: ">h", 0xCA: ">i", 0xCB: ">q"}
        if marker in numbers:
            return self.take(numbers[marker])
        kinds = {0x80: "text", 0x90: "list", 0xA0: "map", 0xB0: "struct"}
        if marker < 0xC0:
            kind, size = kinds[marker & 0xF0], marker & 0x0F
        else:
            base = {0xCC: "bytes", 0xD0: "text", 0xD4: "list", 0xD8: "map"}
            kind = base[marker & 0xFC]
            size = self.take((">B", ">H", ">I")[marker & 0x03])
        if kind == "bytes":
            return self.raw(size)
        if kind == "text":
            return self.raw(size).decode()
        if kind == "list":
            return [self.value() for _ in range(size)]
        if kind == "map":
            return {self.value(): self.value() for _ in range(size)}
        tag = self.take(">B")
        return (tag, [self.value() for _ in range(size)])


class Connection:
    def __init__(self, uri, user="neo4j", password="password"):
        address = urlparse(uri)
        self.socket = socket.create_connection((address.hostname, address.port), 20)
        self.stream = self.socket.makefile("rb")
        self.socket.sendall(bytes.fromhex("6060B017") + bytes([0, 0, 0, 5]) + bytes(12))
        version = self.stream.read(4)
        if version != bytes([0, 0, 0, 5]):
            raise RuntimeError(f"unexpected Bolt version {version!r}")
        answer = self.ask(
            HELLO,
            {
                "user_agent": "parity/1",
                "scheme": "basic",
                "principal": user,
                "credentials": password,
            },
        )
        if answer[-1][0] != "SUCCESS":
            raise RuntimeError(f"HELLO: {answer}")

    def send(self, tag, *fields):
        data = bytes([0xB0 + len(fields), tag]) + b"".join(map(pack, fields))
        chunks = b""
        for start in range(0, len(data), 0xFFFF):
            chunk = data[start : start + 0xFFFF]
            chunks += struct.pack(">H", len(chunk)) + chunk
        self.socket.sendall(chunks + b"\0\0")

    def answer(self):
        """Return the answers to one message: any records, then the last answer."""
        answers = []
        while True:
            data = b""
            while True:
                header = self.stream.read(2)
                if len(header) < 2:
                    return answers + [("CLOSED", None)]
                size = struct.unpack(">H", header)[0]
                if size == 0 and data:
                    break
                data += self.stream.read(size)
            tag, fields = _Reader(data).value()
            answers.append((ANSWERS.get(tag, hex(tag)), fields[0] if fields else None))
            if answers[-1][0] != "RECORD":
                return answers

    def ask(self, tag, *fields):
        self.send(tag, *fields)
        return self.answer()

    def close(self):
        self.stream.close()
        self.socket.close()
