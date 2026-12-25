# Jeeves

Jeeves is a command-line tool that keeps folders of media matching their
metadata, starting with music. What it knows about an album lives in a small
folder beside the files, so there is no database to keep in sync, and every
change is shown before it is made.

It is in early development and can't manage a library yet. See
[DESIGN.md](DESIGN.md) for how it is meant to work and the order it is being
built in.

## Development

The Nix dev shell has every tool needed to build and test:

```sh
nix develop
cargo test
```

## License

MIT, see [LICENSE](LICENSE).
