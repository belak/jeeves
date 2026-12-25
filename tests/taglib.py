"""Reads and writes tags and covers with TagLib, to check Jeeves against."""

import sys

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
            data = "".join(pairs).encode()
            f.pictures = [taglib.Picture(data, "image/png", "", "Front Cover")]
        elif command == "covers":
            for picture in f.pictures:
                print(picture.picture_type, picture.data.decode())
        else:
            for name in sorted(f.tags):
                for value in f.tags[name]:
                    print(f"{name}={value}")


main()
