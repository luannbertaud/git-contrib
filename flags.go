package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
)

// usageText is the full, hand-written help block. Every flag is documented.
const usageText = `git-contrib — count current blame lines per contributor

USAGE:
  git-contrib [flags] [repo-path]

DESCRIPTION:
  Runs ` + "`git blame`" + ` (using the locally installed git client) over every
  tracked file in a repository and tallies, per contributor identified by
  email, how many lines they currently own in the working-tree state.
  Results are printed sorted by line count, descending.

ARGUMENTS:
  repo-path           Path to the git repository to analyze. Default: "." (the
                      current directory).

FLAGS:
  --jobs <n>          Number of parallel ` + "`git blame`" + ` workers to run.
                      Higher values use more CPU/processes but finish faster on
                      multi-core machines. Default: number of CPUs (%d on this
                      machine).

  --aliases <file>    Path to an email alias file that merges several emails
                      into one contributor. Each line is:
                          canonical@example.com = alt1@old.com, alt2@corp.com
                      '#' begins a comment; blank lines are ignored. Matching is
                      case-insensitive. The repository's .mailmap is ALSO
                      honored automatically by git blame. Default: none.

  --top <n>           Show only the top N contributors. 0 means show all.
                      Default: 0.

  --rev <commit-ish>  Blame the repository as it was at this commit/branch/tag
                      instead of the current working tree. The file set is taken
                      from that commit's tree. Default: working tree.

  --before <date>     Blame as of the last commit at or before this date (any
                      format git accepts, e.g. "2024-01-01" or "2 weeks ago").
                      Combine with --rev to walk that branch; otherwise HEAD.
                      Default: none.

  --follow-moves      Enable git blame's -M -C rename/copy detection. Attributes
                      moved/copied code to its original author, but is
                      noticeably slower. Default: off.

  --json              Output results as JSON instead of the text table. Disables
                      the interactive TUI. Default: off.

  --quiet             Disable the interactive TUI / progress display; print only
                      the final results. Default: off.

  -h, --help          Show this help and exit.

  (Long flags also accept a single dash, e.g. -jobs is the same as --jobs.)

NOTES:
  * The TUI is shown only when stderr is a terminal and neither -quiet nor
    -json is set; the progress UI is drawn on stderr so stdout stays clean for
    piping the results.
  * For repeated runs on a large repository, run ` + "`git commit-graph write`" + `
    once to speed up git's history traversal.

EXAMPLES:
  git-contrib
  git-contrib /path/to/repo
  git-contrib --jobs 16 --top 20 /path/to/repo
  git-contrib --aliases authors.txt --json /path/to/repo > stats.json
  git-contrib --before 2024-01-01 /path/to/repo
  git-contrib --rev v1.0.0 /path/to/repo
`

// newFlagSet builds the flag set with the custom usage printer.
func newFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("git-contrib", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, usageText, runtime.NumCPU())
	}
	return fs
}

// runHeadless runs the engine without a TUI (piped output, -quiet, or -json).
// It emits terse progress to stderr unless quiet.
func runHeadless(eng *engine) ([]contrib, int, error) {
	files, _, err := eng.listFiles()
	if err != nil {
		return nil, 0, err
	}
	if !eng.cfg.quiet && !eng.cfg.jsonOut {
		fmt.Fprintf(os.Stderr, "Blaming %d files in %s with %d workers...\n", len(files), eng.gitDir, eng.cfg.jobs)
	}
	contribs, skipped, err := eng.blame(files, nil)
	return contribs, skipped, err
}
