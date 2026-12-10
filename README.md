# TLDR

TLDR is a small, local-first tech news reader. It brings Hacker News and RSS or
Atom publications into one clean reading view. Feeds and bookmarks are saved
on your computer.

<p>
  <img alt="TLDR in light mode, showing stories from its default sources" src="docs/screenshot-light.png" width="49%">
  <img alt="TLDR in dark mode, showing the same stories" src="docs/screenshot-dark.png" width="49%">
</p>

## Run

Requires Go 1.26 or newer.

```sh
go run .
```

Then open [http://localhost:8537](http://localhost:8537). The first launch adds
Hacker News, The Verge, Ars Technica, the GitHub Blog, BleepingComputer, and 404
Media. When a newer version adds a default source, your existing library gets
it the next time TLDR starts. A default you've removed doesn't come back. Use
the `+` beside Sources to add another publication with its RSS or Atom URL, or
just its website address if the site advertises a feed. Hover over a source and
use ✎ to rename it or change its feed URL, or × to remove it. Bookmarks and
feed choices are stored in your operating system's app config directory under
`tldr/library.json`.

TLDR runs on port 8537 because those digits spell TLDR on a phone keypad. It
used to run on 8787, but Artex uses that port, and so do `wrangler dev` and
RStudio Server.

To use a different port, set `TLDR_PORT`:

```sh
TLDR_PORT=9000 go run .
```

To keep `library.json` in a different folder, set `TLDR_DATA_DIR`. The file is
saved directly in that folder, with no `tldr` subfolder:

```sh
TLDR_DATA_DIR=~/tldr-data go run .
```

## Install

To install `tldr` as a command, run this from the repository root:

```sh
go install .
```

Then start it from anywhere:

```sh
tldr
```

As with `go run .`, open [http://localhost:8537](http://localhost:8537), or the
port set in `TLDR_PORT`.

`go install` puts the binary in `$(go env GOPATH)/bin` (or `$GOBIN` if set).
Make sure that directory is on your `PATH`.
