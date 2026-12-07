<!-- Template for GitHub release notes. Copy it, fill in the parts in <>, and delete this comment. -->

## What changed

- <One line per change, written for someone using prq, not for its developers.>

<If this release changes the database: "This release adds <columns/tables> to the database. prq saves a copy to `~/.prq/prq.db.bak-v<N>` before the change. Older versions keep working on the updated database.">
<If this release changes the API in a way agents could notice, say what and how to adapt.>

## Install

Pick one.

**From source** (needs Go 1.26 or later):

```bash
git fetch --tags && git checkout <version> && make install
```

**With Go:**

```bash
go install github.com/thakreyn/prq@<version>
```

**Binary:** download the file for your machine below (`darwin-arm64` for Apple silicon Macs, `darwin-amd64` for Intel Macs), then:

```bash
chmod +x prq-<version>-darwin-arm64
mv prq-<version>-darwin-arm64 ~/.local/bin/prq
launchctl kickstart -k gui/$(id -u)/com.prq
```

macOS blocks binaries downloaded in a browser. Download with `curl -LO`, or run `xattr -d com.apple.quarantine` on the file first.

Check it: `prq -version` should print `prq <version>`.

## Roll back

Install the previous version, `<previous version>`, the same way. Your queue in `~/.prq` is kept.
