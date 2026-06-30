# git-contrib

Counts, **per contributor (by email), how many lines they currently own** across
all tracked files of a git repository — i.e. the result of running `git blame`
on the working-tree state and tallying the surviving lines.

It shells out to your **locally installed `git`** client (nothing is installed
globally), blames files **in parallel**, and shows a live **Bubble Tea** TUI
with repo info, progress, ETA and throughput.

## Requirements

- Go 1.26+
- `git` on your `PATH`

## Quick start (no Go needed)

Download the latest released binary and run it against the current repo in one
line:

```sh
curl -fsSL https://raw.githubusercontent.com/luannbertaud/git-contrib/main/run.sh | sh
```

`run.sh` detects your OS/arch, downloads the matching binary from the latest
GitHub release into a temp directory, and runs it. Forward flags/args with
`-s --`:

```sh
curl -fsSL https://raw.githubusercontent.com/luannbertaud/git-contrib/main/run.sh \
  | sh -s -- --top 10 /path/to/repo
```

## Build from source

```sh
go build -o git-contrib .      # produces ./git-contrib
# or run directly:
go run . [flags] [repo-path]
```

Dependencies (Charm `bubbletea`/`bubbles`/`lipgloss`) are ordinary Go modules
fetched into your local module cache by `go build` — no global installation.

## Releases

Pushing a `v*` tag triggers the [release workflow](.github/workflows/release.yml),
which cross-compiles binaries for linux/darwin (amd64 + arm64) and windows/amd64
and attaches them to a GitHub Release as `git-contrib_<os>_<arch>`. The CI
workflow checks formatting, `go vet`, and the build on every push/PR.

## Usage

```
git-contrib [flags] [repo-path]
```

Long flags use the `--flag` convention; a single dash (`-flag`) also works.

| Flag | Description | Default |
|------|-------------|---------|
| `repo-path` (arg) | Repository to analyze | `.` |
| `--jobs <n>` | Parallel `git blame` workers | number of CPUs |
| `--aliases <file>` | Merge several emails into one contributor (see below) | none |
| `--top <n>` | Show only the top N contributors (0 = all) | `0` |
| `--rev <commit-ish>` | Blame at this commit/branch/tag instead of the working tree | working tree |
| `--before <date>` | Blame as of the last commit at/before this date | none |
| `--follow-moves` | Enable `git blame -M -C` rename/copy detection (slower) | off |
| `--json` | Emit JSON instead of the table (disables the TUI) | off |
| `--quiet` | No TUI/progress; results only | off |
| `-h`, `--help` | Full help | |

Run `git-contrib --help` for the complete, self-documenting help.

### Examples

```sh
git-contrib                                     # current repo, table
git-contrib --jobs 16 --top 20 /path/to/repo    # 16 workers, top 20
git-contrib --json /path/to/repo > stats.json   # machine-readable
git-contrib --aliases authors.txt .             # merge identities
git-contrib --before 2024-01-01 .               # snapshot at a date
git-contrib --rev v1.0.0 .                      # snapshot at a tag
```

## Blaming a point in time

By default the **current working tree** is analyzed. To see ownership as it was
historically:

- `--rev <commit-ish>` blames a specific commit, branch, or tag.
- `--before <date>` resolves to the last commit at or before a date (any format
  git understands: `2024-01-01`, `"2 weeks ago"`, …). Combine with `--rev` to
  walk that branch instead of `HEAD`.

When a snapshot is used, the **file set comes from that commit's tree** (via
`git ls-tree`), not the current index — so files added or removed since then are
accounted for correctly, and there are no "Not Committed Yet" lines.

## Identity merging

Two ways to fold several emails into one person:

1. **`.mailmap`** — git blame honors a repository's `.mailmap` automatically.
2. **`-aliases <file>`** — a simple file (case-insensitive):

   ```
   # canonical = alternates, comma-separated
   jane@corp.com = jane@personal.com, jane.doe@old.com
   ```

## How it's fast

- Uses `git blame --incremental`, the format git documents for tooling: each
  commit's author info is emitted **once**, then compact line-range records.
- Skips `-M`/`-C` rename detection by default (it's the main blame slowdown;
  enable with `-follow-moves` when you want it).
- Runs one `git blame` per file across a worker pool (`-jobs`).
- Passes `core.preloadIndex` / `core.commitGraph` per invocation. For repeated
  runs on a big repo, run once: `git commit-graph write`.

## Output

The TUI is drawn on **stderr**; the final table or JSON goes to **stdout**, so
piping/redirecting stdout stays clean:

```sh
git-contrib . | head        # only the table reaches the pipe
```

Binary / unblameable files (and submodules) are skipped and reported as a count
at the end.
