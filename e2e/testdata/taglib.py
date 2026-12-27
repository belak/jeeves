"""Reads and writes tags and pictures with TagLib, to check Jeeves against."""

import hashlib
import sys
from pathlib import Path

import taglib


def main() -> None:
    command, path, *pairs = sys.argv[1:]
    with taglib.File(path, save_on_exit=command in ("set", "pictures")) as f:
        if command == "set":
            f.tags.clear()
            for pair in pairs:
                name, value = pair.split("=", 1)
                f.tags.setdefault(name, []).append(value)
        elif command == "pictures":
            f.pictures = []
            for pair in pairs:
                kind, description, image = pair.split("=", 2)
                data = Path(image).read_bytes()
                mime = "image/png" if data[:4] == b"\x89PNG" else "image/jpeg"
                f.pictures += [taglib.Picture(data, mime, description, kind)]
        elif command == "covers":
            for p in f.pictures:
                md5 = hashlib.md5(p.data).hexdigest()
                print(p.picture_type, p.mime_type, p.description, md5, sep=", ")
        else:
            for name in sorted(f.tags):
                for value in f.tags[name]:
                    print(f"{name}={value}")


main()
