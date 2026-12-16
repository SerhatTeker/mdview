# mdview

A local markdown preview. `mdview` serves one markdown file at
`http://127.0.0.1:<port>` as a clean page in light and dark, draws
[mermaid](https://mermaid.js.org) diagrams, and reloads the page when you save
the file. It comes with a small Neovim plugin that adds one command, `:MDView`.

## Get the binary

Build it with Go:

```sh
go build -o bin/mdview .
```

Or let the plugin fetch it. On every install and update, the plugin's
`build.lua` deletes `bin/mdview` and downloads the prebuilt archive for your OS
and arch (darwin or linux, amd64 or arm64) for the version in `release/VERSION`.
It checks the archive's sha256 against `release/SHA256SUMS`, which is committed
in this repo, never fetched from the server. If the sum does not match, the
archive is deleted, the build fails and there is no `bin/mdview`. If the
download fails and Go is installed, it runs `go build -o bin/mdview .` instead.
When there is still no `bin/mdview` and no `mdview` on your `PATH`, `:MDView`
tries the same download, then the same build.

The plugin needs `curl`, `tar` and `shasum` or `sha256sum` for the download.

## Use it on its own

```sh
mdview [--port N] [--idle D] [--no-toc] notes.md
```

The first line on stdout is the URL. Without `--port` it picks a free port.

The server stops by itself when no page has been open for the `--idle` grace
period, 60s by default (a Go duration such as `30s` or `2m`; `0` never stops).
A page reload or a tab closed for a moment does not stop it. It then writes
one line to stderr and exits 0.

## Table of contents

On a window 1360px wide or more, a table of contents sits right of the text.
It lists the page's h1 to h3 headings, nested by level, and highlights the
section you are reading as you scroll. A page with fewer than 2 headings has
none. It is on by default.

The `TOC` switch in the top-right corner, or the `t` key, hides and shows it;
the text re-centers. `t` does nothing with Ctrl, Alt or Meta held, or while
you type in a field. The choice holds when a save reloads the page, for as
long as the tab is open. On narrower windows, and when printing, neither the
table of contents nor the switch shows.

To start with it hidden, pass `--no-toc`, or set `MDVIEW_TOC=0` (or `false`).
`MDVIEW_TOC=1` (or `true`), or leaving it unset, starts with it shown; any
other value prints the usage and exits 2. The flag wins over the variable:
`MDVIEW_TOC=1 mdview --no-toc notes.md` starts with it hidden. The switch and
`t` still show and hide it on the page. The Neovim plugin passes the variable
through, so set it in the shell that starts Neovim.

## Neovim

With [lazy.nvim](https://github.com/folke/lazy.nvim):

```lua
{ "SerhatTeker/mdview" }
```

lazy.nvim runs the plugin's `build.lua` after every install and update, so
`bin/mdview` is always the release binary for the checked-out version (or one
built with Go if the download fails). To always build from source instead, add
`build = "go build -o bin/mdview ."`. For a local checkout, add
`dir = "~/code/mdview"`.

Other plugin managers do not run `build.lua`, so add the step yourself. With
vim-plug:

```vim
Plug 'SerhatTeker/mdview', { 'do': 'nvim --headless -l build.lua' }
```

With packer:

```lua
use({ "SerhatTeker/mdview", run = "nvim --headless -l build.lua" })
```

Either can run `go build -o bin/mdview .` instead to build from source.

In a markdown buffer, run `:MDView`. It starts the server on the buffer's file
and opens the page in your browser. Run it again to open the page again; it
keeps one server per buffer, and `:MDView` on a running server only opens the
page again.

The server stops in any of these ways:

- `:MDViewStop` stops the current buffer's server.
- The idle shutdown: when no page has been open for 60s (`--idle`), the server
  exits by itself, with no error in Neovim. The next `:MDView` starts a new one.
- Wiping the buffer or quitting Neovim.

There are no keymaps; map the commands yourself if you want them.

To download from somewhere else (a mirror, or a local server for testing):

```lua
require("mdview").setup({ release_url = "https://example.com/mdview/releases" })
```

The archive is fetched from
`<release_url>/download/<version>/mdview_<version>_<os>_<arch>.tar.gz`.

## Security

Every response carries this Content-Security-Policy:

```
default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'
```

Raw HTML in the markdown is dropped when rendering, so it never reaches the
page. Mermaid still runs in the page and draws from the file's text, so the
policy keeps any script in the page from reaching the network or loading
anything from another origin, and previewing a file you did not write cannot
leak it. The server listens on 127.0.0.1 only, and mermaid is bundled in the
binary, so no CDN is involved.

## Update mermaid

```sh
go run ./tools/update-assets
```

It fetches the pinned mermaid package from the npm registry, checks its sha512
integrity and its provenance attestation (the mermaid-js/mermaid repo and its
release workflow), writes `assets/vendor/mermaid.min.js` and updates
`assets/vendor/SHA256SUMS`. A test checks the embedded file against that list.

## Tests

```sh
go test ./...
nvim --headless -u NONE -l test/mdview_test.lua
```

## Release

```sh
go run ./tools/release v0.1.0
git add release && git commit -m "Release v0.1.0"
git tag -a v0.1.0 -m v0.1.0
git push origin HEAD v0.1.0
```

`tools/release` builds `mdview` for darwin and linux, amd64 and arm64, and packs each with
this README and the LICENSE as `dist/mdview_<version>_<os>_<arch>.tar.gz`. The archives are
reproducible: the same tree gives the same bytes. It writes their sums to
`dist/SHA256SUMS` and copies them, with the version, to `release/`, which the
plugin reads. It uploads nothing.

Pushing the tag runs the [release workflow](.github/workflows/release.yml). It
runs `go vet` and `go test`, then `go run ./tools/release -check <tag>`, which
fails unless the tag equals `release/VERSION` and the archives it builds match
`release/SHA256SUMS`. Then it creates the GitHub release with the four archives
and `SHA256SUMS`. Nothing is uploaded by hand. Run the same check locally
before you push the tag.

## License

MIT, see [LICENSE](LICENSE).
