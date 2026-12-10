#!/usr/bin/env python3
# packaging/build/msi-sort.py: puts the rows of every table of an MSI in
# the order Windows Installer reads them, sorted by their primary key as
# stored (strings by string id, integers by value, NULL first), in place.
#
#   msi-sort.py FILE          sort; prints the tables it reordered
#   msi-sort.py --check FILE  exit status 1 if a table is not sorted
#
# Why (DECISIONS.md, "MSI tables sorted by key"): Windows Installer fails
# to load a table whose rows are not in key order (notes 2211 and 2229 in
# the log, msiexec 1603), and the libmsi of the pinned msitools (wixl)
# does not always write them so: the Upgrade table of a MajorUpgrade
# (a NULL VersionMin or VersionMax in a key column) came out unsorted.
# msitools fixed it upstream after 0.106 ("save table rows sorted by their
# primary key"); this script does the same for the pinned build.
#
# Only the bytes of the table streams change, in place (a permutation of
# the rows keeps each stream's size): the compound file's structure, the
# string pool and every other stream stay as they are. Python 3 standard
# library only (the rpm tool image's python3). Fails on anything it does
# not understand rather than guess.
import struct
import sys

MIME = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz._"
FREESECT, ENDOFCHAIN = 0xFFFFFFFF, 0xFFFFFFFE
MSITYPE_VALID, MSITYPE_STRING, MSITYPE_NULLABLE, MSITYPE_KEY = 0x0100, 0x0800, 0x1000, 0x2000


def die(msg):
    print("msi-sort: " + msg, file=sys.stderr)
    sys.exit(2)


def decode_name(name):
    """An MSI stream name as written: (True, "Upgrade") for a table."""
    table, out = False, []
    for ch in name:
        c = ord(ch)
        if c == 0x4840:
            table = True
        elif 0x3800 <= c < 0x4800:
            c -= 0x3800
            out.append(MIME[c & 0x3F] + MIME[c >> 6])
        elif 0x4800 <= c < 0x4840:
            out.append(MIME[c - 0x4800])
        else:
            out.append(ch)
    return table, "".join(out)


class CompoundFile:
    """The root storage's streams of a compound file, as lists of byte
    ranges of the file, read and written in place."""

    def __init__(self, data):
        self.data = data
        if data[:8] != bytes.fromhex("D0CF11E0A1B11AE1"):
            die("not a compound file")
        sshift, mshift = struct.unpack_from("<HH", data, 0x1E)
        self.ss, self.ms = 1 << sshift, 1 << mshift
        nfat, dirstart = struct.unpack_from("<II", data, 0x2C)
        self.cutoff, minifat, nminifat, difat, ndifat = struct.unpack_from("<IIIII", data, 0x38)
        fatsects = list(struct.unpack_from("<109I", data, 0x4C))
        per = self.ss // 4
        while difat not in (FREESECT, ENDOFCHAIN) and ndifat > 0:
            vals = struct.unpack_from("<%dI" % per, data, self.off(difat))
            fatsects += vals[:-1]
            difat, ndifat = vals[-1], ndifat - 1
        fatsects = [s for s in fatsects if s != FREESECT][:nfat]
        if len(fatsects) != nfat:
            die("the FAT has %d sectors, the header says %d" % (len(fatsects), nfat))
        self.fat = []
        for s in fatsects:
            self.fat += struct.unpack_from("<%dI" % per, data, self.off(s))
        self.minifat = []
        if nminifat:
            for s in self.chain(minifat):
                self.minifat += struct.unpack_from("<%dI" % per, data, self.off(s))
        # The directory: 128-byte entries.
        dirdata = b"".join(data[self.off(s):self.off(s) + self.ss] for s in self.chain(dirstart))
        self.entries = [dirdata[i:i + 128] for i in range(0, len(dirdata), 128)]
        root = self.entry(0)
        if root["type"] != 5:
            die("the first directory entry is not the root")
        self.ministream = self.ranges(root["start"], root["size"], mini=False)
        self.streams = {}
        self.walk(root["child"])

    def off(self, sect):
        return (sect + 1) * self.ss

    def chain(self, start, mini=False):
        fat = self.minifat if mini else self.fat
        out, seen = [], set()
        while start not in (ENDOFCHAIN, FREESECT):
            if start in seen or start >= len(fat):
                die("a broken sector chain")
            seen.add(start)
            out.append(start)
            start = fat[start]
        return out

    def entry(self, i):
        e = self.entries[i]
        nlen = struct.unpack_from("<H", e, 64)[0]
        name = e[:max(nlen - 2, 0)].decode("utf-16-le")
        typ = e[66]
        left, right, child = struct.unpack_from("<III", e, 68)
        start, size = struct.unpack_from("<IQ", e, 116)
        if self.ss == 512:
            size &= 0xFFFFFFFF
        return dict(name=name, type=typ, left=left, right=right, child=child, start=start, size=size)

    def walk(self, i):
        stack = [i]
        while stack:
            i = stack.pop()
            if i == FREESECT:
                continue
            if i >= len(self.entries):
                die("a broken directory tree")
            e = self.entry(i)
            stack += [e["left"], e["right"]]
            if e["type"] == 2:
                mini = e["size"] < self.cutoff
                self.streams[e["name"]] = self.ranges(e["start"], e["size"], mini)

    def ranges(self, start, size, mini):
        """The (file offset, length) pieces of a stream, in order."""
        out, left = [], size
        unit = self.ms if mini else self.ss
        for s in self.chain(start, mini):
            if left <= 0:
                break
            n = min(unit, left)
            if mini:
                pos = s * self.ms
                piece, within = pos // self.ss, pos % self.ss
                if piece >= len(self.ministream):
                    die("a mini sector beyond the mini stream")
                out.append((self.ministream[piece][0] + within, n))
            else:
                out.append((self.off(s), n))
            left -= n
        if left > 0:
            die("a stream shorter than its size")
        return out

    def read(self, name):
        return b"".join(self.data[o:o + n] for o, n in self.streams[name])

    def write(self, name, buf):
        pos = 0
        for o, n in self.streams[name]:
            self.data[o:o + n] = buf[pos:pos + n]
            pos += n
        if pos != len(buf):
            die("a stream of another size")


def load(cf):
    tables = {}
    for raw in cf.streams:
        istable, name = decode_name(raw)
        if istable:
            tables[name] = raw
    for need in ("_StringPool", "_StringData", "_Tables", "_Columns"):
        if need not in tables:
            die("no %s stream" % need)
    pool, sdata = cf.read(tables["_StringPool"]), cf.read(tables["_StringData"])
    if len(pool) < 4 or len(pool) % 4:
        die("a string pool of %d bytes" % len(pool))
    strref = 3 if struct.unpack_from("<H", pool, 2)[0] & 0x8000 else 2
    strings, i, n, offset, count = {}, 1, 1, 0, len(pool) // 4
    while i < count:
        ln, refs = struct.unpack_from("<HH", pool, i * 4)
        if ln == 0 and refs == 0:
            i, n = i + 1, n + 1
            continue
        if ln == 0:
            i += 1
            lo, hi = struct.unpack_from("<HH", pool, i * 4)
            ln = (hi << 16) + lo
        i += 1
        strings[n] = sdata[offset:offset + ln].decode("latin-1")
        offset += ln
        n += 1
    if offset != len(sdata):
        die("the string data has %d bytes, the pool %d" % (len(sdata), offset))

    def string(v):
        if v not in strings:
            die("string id %d is not in the pool" % v)
        return strings[v]

    # The two system tables' columns, as Windows defines them.
    S64 = MSITYPE_VALID | MSITYPE_STRING | 0x400 | 64
    I2 = MSITYPE_VALID | 2
    schema = {
        "_Tables": [(S64 | MSITYPE_KEY)],
        "_Columns": [S64 | MSITYPE_KEY, I2 | MSITYPE_KEY, S64, I2],
    }
    widths = lambda types: [column_width(t, strref) for t in types]
    t = cf.read(tables["_Tables"])
    names = [string(v) for v in columns(t, widths(schema["_Tables"]))[0]]
    c = cf.read(tables["_Columns"])
    ctab, cnum, _, ctype = columns(c, widths(schema["_Columns"]))
    cols = {}
    for tb, num, ty in zip(ctab, cnum, ctype):
        cols.setdefault(string(tb), []).append((num - 0x8000, ty - 0x8000))
    for name in names:
        cs = sorted(cols.get(name, []))
        if [num for num, _ in cs] != list(range(1, len(cs) + 1)):
            die("table %s has the columns %s" % (name, [num for num, _ in cs]))
        schema[name] = [ty for _, ty in cs]
    for name in tables:
        if name in ("_StringPool", "_StringData"):
            continue
        if name not in schema:
            die("a table stream %s that _Tables and _Columns do not describe" % name)
    return tables, schema, strref


def column_width(ty, strref):
    if (ty & ~MSITYPE_NULLABLE & (MSITYPE_STRING | MSITYPE_VALID)) == MSITYPE_STRING:
        return 2  # a stream column
    if ty & MSITYPE_STRING:
        return strref
    if (ty & 0xFF) <= 2:
        return 2
    if (ty & 0xFF) == 4:
        return 4
    die("a column type 0x%x" % ty)


def columns(buf, widths):
    """The values of a table stream, column by column (as stored)."""
    size = sum(widths)
    if len(buf) % size:
        die("a table stream of %d bytes, rows of %d" % (len(buf), size))
    rows, pos, out = len(buf) // size, 0, []
    for w in widths:
        out.append([int.from_bytes(buf[pos + w * r:pos + w * r + w], "little") for r in range(rows)])
        pos += w * rows
    return out


def sort_table(buf, types, strref):
    """(the stream with its rows sorted by key, whether it changed,
    whether two rows share a key)."""
    widths = [column_width(t, strref) for t in types]
    vals = columns(buf, widths)
    rows = len(vals[0]) if vals else 0
    keys = [i for i, t in enumerate(types) if t & MSITYPE_KEY]
    key = lambda r: tuple(vals[k][r] for k in keys)
    order = sorted(range(rows), key=key)  # stable
    dup = len({key(r) for r in range(rows)}) != rows
    out = bytearray()
    for w, col in zip(widths, vals):
        for r in order:
            out += col[r].to_bytes(w, "little")
    return bytes(out), order != list(range(rows)), dup


def main():
    args = sys.argv[1:]
    check = bool(args) and args[0] == "--check"
    if check:
        args = args[1:]
    if len(args) != 1:
        die("usage: msi-sort.py [--check] FILE")
    path = args[0]
    with open(path, "rb") as f:
        data = bytearray(f.read())
    cf = CompoundFile(data)
    tables, schema, strref = load(cf)
    unsorted, bad = [], False
    for name in sorted(tables):
        if name in ("_StringPool", "_StringData"):
            continue
        buf = cf.read(tables[name])
        new, changed, dup = sort_table(buf, schema[name], strref)
        if dup:
            print("msi-sort: table %s has two rows with one key" % name, file=sys.stderr)
            bad = True
        if changed:
            unsorted.append(name)
            if not check:
                cf.write(tables[name], new)
    if check:
        if unsorted:
            print("msi-sort: rows not in key order: " + " ".join(unsorted), file=sys.stderr)
        sys.exit(1 if unsorted or bad else 0)
    if bad:
        sys.exit(1)
    if unsorted:
        with open(path, "r+b") as f:
            f.write(data)
    print("msi-sort: sorted " + (" ".join(unsorted) if unsorted else "nothing (all in key order)"))


if __name__ == "__main__":
    main()
