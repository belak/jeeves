"""Reads and writes tags and covers with TagLib, to check Jeeves against."""

import hashlib
import sys
from pathlib import Path

import taglib


def main() -> None:
    command, path, *pairs = sys.argv[1:]
    with taglib.File(path, save_on_exit=command in ("set", "cover")) as f:
        if command == "set":
            f.tags.clear()
            for pair in pairs:
                name, value = pair.split("=", 1)
                f.tags.setdefault(name, []).append(value)
        elif command == "cover":
            f.pictures = []
            for pair in pairs:
                kind, image = pair.split("=", 1)
                data = Path(image).read_bytes()
                mime = "image/png" if data[:4] == b"\x89PNG" else "image/jpeg"
                f.pictures += [taglib.Picture(data, mime, "mine", kind)]
        elif command == "covers":
            for picture in f.pictures:
                md5 = hashlib.md5(picture.data).hexdigest()
                print(picture.picture_type, picture.mime_type, md5, sep=", ")
        else:
            for name in sorted(f.tags):
                for value in f.tags[name]:
                    print(f"{name}={value}")


main()
