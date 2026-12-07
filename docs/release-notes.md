<!-- Template for GitHub release notes. Copy it, fill in the parts in <>, and delete this comment. -->

## What changed

- <One line per change, written for someone using prq, not for its developers.>

<If this release changes the database: "This release adds <columns/tables> to the database. prq saves a copy to `~/.prq/prq.db.bak-v<N>` before the change. Older versions keep working on the updated database.">
<If this release changes the API in a way agents could notice, say what and how to adapt.>

## Install

Pick one.

**From source** (needs Go 1.26.3 or later):

```bash
git fetch --tags && git checkout <version> && make install
```

**Binary:** download the file for your machine below (`darwin-arm64` for Apple silicon Macs, `darwin-amd64` for Intel Macs, `linux-amd64` or `linux-arm64` for Linux). On a Mac set up with `make install`:

```bash
chmod +x prq-<version>-darwin-arm64
mv prq-<version>-darwin-arm64 ~/.local/bin/prq
launchctl kickstart -k gui/$(id -u)/com.prq
```

macOS blocks binaries downloaded in a browser. Download with `curl -LO`, or run `xattr -d com.apple.quarantine` on the downloaded file first. On Linux, `chmod +x` the file, put it wherever you run prq from, and restart it.

**With Go** (no launchd service): `go install github.com/thakreyn/prq@<version>` puts `prq` in `~/go/bin`.

Check it: `prq -version` should print `prq <version>`.

## Roll back

Install the previous version, `<previous version>`, from source or as a binary, as above. (`go install` does not replace the binary that launchd runs.) Your queue in `~/.prq` is kept.
