# Jeeves

Jeeves is a command-line tool that keeps folders of media matching their
metadata, starting with music. What it knows about an album lives in a small
folder beside the files, so there is no database to keep in sync, and every
change is shown before it is made.

It is in early development. There is no `import` yet, so albums need a lockfile
written by hand. Try it on copies of files, not on a real library. See
[DESIGN.md](DESIGN.md) for how it is meant to work and the order it is being
built in.

## Usage

```sh
jeeves init music     # make the current folder a library
jeeves status         # list albums that are out of date
jeeves fix            # show what would change, then ask
```

`status` and `fix` cover the current folder and everything below it, or the
folders they are given. `fix --dry-run` only shows the changes, and `fix --yes`
makes them without asking.

## Development

The Nix dev shell has every tool needed to build and test:

```sh
nix develop
cargo test
```

## License

MIT, see [LICENSE](LICENSE).
