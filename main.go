// Command git-contrib counts, per contributor (by email), the number of
// lines they currently own across all tracked files of a git repository, using
// `git blame` on the working-tree state.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"

	"github.com/mattn/go-isatty"
)

// config holds the parsed command-line configuration.
type config struct {
	repo        string
	jobs        int
	aliasesFile string
	top         int
	followMoves bool
	jsonOut     bool
	quiet       bool
	rev         string // commit-ish to blame at ("" = working tree)
	before      string // blame at the last commit before this date
}

// contrib is the running tally for a single contributor.
type contrib struct {
	Email string `json:"email"`
	Name  string `json:"name"`
	Lines int    `json:"lines"`
}

// commitInfo is the author identity attached to a commit during blame parsing.
type commitInfo struct {
	email string
	name  string
}

// headerRE matches a `git blame --incremental` group header:
// "<40-hex-sha> <orig-line> <final-line> <num-lines>".
var headerRE = regexp.MustCompile(`^[0-9a-f]{40} \d+ \d+ (\d+)$`)

func main() {
	cfg, err := parseFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0) // usage already printed by the flag package
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}

	eng, err := newEngine(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	// Decide whether to draw the Bubble Tea TUI: only when interactive output
	// is wanted and stderr is a real terminal (Bubble Tea needs a TTY).
	useTUI := !cfg.quiet && !cfg.jsonOut && isTerminal(os.Stderr)

	var (
		contribs []contrib
		skipped  int
		runErr   error
	)
	if useTUI {
		contribs, skipped, runErr = runWithTUI(eng)
	} else {
		contribs, skipped, runErr = runHeadless(eng)
	}
	if runErr != nil {
		fmt.Fprintln(os.Stderr, "error:", runErr)
		os.Exit(1)
	}

	if err := writeResults(os.Stdout, cfg, eng.asOf, contribs, skipped); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// parseFlags parses argv into a config, with a fully documented usage block.
func parseFlags(argv []string) (config, error) {
	fs := newFlagSet()
	var cfg config
	fs.IntVar(&cfg.jobs, "jobs", runtime.NumCPU(), "")
	fs.StringVar(&cfg.aliasesFile, "aliases", "", "")
	fs.IntVar(&cfg.top, "top", 0, "")
	fs.BoolVar(&cfg.followMoves, "follow-moves", false, "")
	fs.BoolVar(&cfg.jsonOut, "json", false, "")
	fs.BoolVar(&cfg.quiet, "quiet", false, "")
	fs.StringVar(&cfg.rev, "rev", "", "")
	fs.StringVar(&cfg.before, "before", "", "")

	if err := fs.Parse(argv); err != nil {
		return cfg, err
	}
	if cfg.jobs < 1 {
		return cfg, fmt.Errorf("-jobs must be >= 1, got %d", cfg.jobs)
	}
	if cfg.top < 0 {
		return cfg, fmt.Errorf("-top must be >= 0, got %d", cfg.top)
	}

	cfg.repo = "."
	if rest := fs.Args(); len(rest) > 0 {
		if len(rest) > 1 {
			return cfg, fmt.Errorf("expected at most one repo-path argument, got %d", len(rest))
		}
		cfg.repo = rest[0]
	}
	return cfg, nil
}

// writeResults renders the final tally to w as either a table or JSON.
func writeResults(w *os.File, cfg config, asOf string, contribs []contrib, skipped int) error {
	total := 0
	for _, c := range contribs {
		total += c.Lines
	}

	shown := contribs
	if cfg.top > 0 && cfg.top < len(shown) {
		shown = shown[:cfg.top]
	}

	if cfg.jsonOut {
		type row struct {
			Rank    int     `json:"rank"`
			Email   string  `json:"email"`
			Name    string  `json:"name"`
			Lines   int     `json:"lines"`
			Percent float64 `json:"percent"`
		}
		out := struct {
			Repo         string `json:"repo"`
			AsOf         string `json:"as_of"`
			TotalLines   int    `json:"total_lines"`
			Contributors int    `json:"contributors"`
			SkippedFiles int    `json:"skipped_files"`
			Rows         []row  `json:"rows"`
		}{Repo: cfg.repo, AsOf: asOf, TotalLines: total, Contributors: len(contribs), SkippedFiles: skipped}
		for i, c := range shown {
			out.Rows = append(out.Rows, row{
				Rank: i + 1, Email: c.Email, Name: c.Name, Lines: c.Lines,
				Percent: pct(c.Lines, total),
			})
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}

	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tLINES\t%\tCONTRIBUTOR\tEMAIL")
	for i, c := range shown {
		fmt.Fprintf(tw, "%d\t%d\t%.1f%%\t%s\t%s\n", i+1, c.Lines, pct(c.Lines, total), c.Name, c.Email)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "\n%d lines across %d contributor(s)", total, len(contribs))
	if skipped > 0 {
		fmt.Fprintf(w, "; %d file(s) skipped (binary/unblameable)", skipped)
	}
	if asOf != "" && asOf != "working tree" {
		fmt.Fprintf(w, "; as of %s", asOf)
	}
	fmt.Fprintln(w)
	return nil
}

func pct(n, total int) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(n) / float64(total)
}

// ----- engine ---------------------------------------------------------------

// engine runs git over the repository and produces the contributor tally.
type engine struct {
	cfg     config
	gitDir  string            // resolved repo path passed to `git -C`
	aliases map[string]string // alt email -> canonical email

	snapshot string // resolved commit SHA to blame at; "" means the working tree
	asOf     string // human-readable description of the snapshot
}

func newEngine(cfg config) (*engine, error) {
	abs, err := filepath.Abs(cfg.repo)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("repo path %q: %w", cfg.repo, err)
	}
	// Validate that this is a git work tree using the local git client.
	out, err := runGit(abs, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return nil, fmt.Errorf("%q is not a git repository (or not a work tree)", cfg.repo)
	}

	aliases, err := loadAliases(cfg.aliasesFile)
	if err != nil {
		return nil, err
	}

	snapshot, asOf, err := resolveSnapshot(abs, cfg.rev, cfg.before)
	if err != nil {
		return nil, err
	}
	return &engine{cfg: cfg, gitDir: abs, aliases: aliases, snapshot: snapshot, asOf: asOf}, nil
}

// resolveSnapshot turns the optional --rev/--before selectors into a concrete
// commit SHA to blame at. It returns ("", "working tree", nil) when neither is
// set, meaning the current working-tree state is used.
func resolveSnapshot(dir, rev, before string) (sha, desc string, err error) {
	if rev == "" && before == "" {
		return "", "working tree", nil
	}
	if before != "" {
		base := rev
		if base == "" {
			base = "HEAD"
		}
		out, err := runGit(dir, "rev-list", "-1", "--before="+before, base)
		if err != nil {
			return "", "", fmt.Errorf("resolving --before %q on %q: %w", before, base, err)
		}
		sha = strings.TrimSpace(string(out))
		if sha == "" {
			return "", "", fmt.Errorf("no commit on %q at or before %q", base, before)
		}
	} else {
		out, err := runGit(dir, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
		if err != nil {
			return "", "", fmt.Errorf("--rev %q is not a valid commit", rev)
		}
		sha = strings.TrimSpace(string(out))
	}
	// Describe the snapshot as "<short-sha> <commit-date>" for display.
	if out, err := runGit(dir, "show", "-s", "--format=%h %cs", sha); err == nil {
		desc = strings.TrimSpace(string(out))
	} else {
		desc = sha
	}
	return sha, desc, nil
}

// listFiles returns the tracked files and the total size in bytes (used to
// weight the ETA more accurately than a raw file count). When a snapshot
// revision is set, the file set comes from that commit's tree; otherwise it
// comes from the current working tree.
func (e *engine) listFiles() (files []string, totalBytes int64, err error) {
	if e.snapshot != "" {
		return e.listTreeFiles()
	}
	out, err := runGit(e.gitDir, "ls-files", "-z")
	if err != nil {
		return nil, 0, fmt.Errorf("git ls-files: %w", err)
	}
	for _, name := range strings.Split(string(out), "\x00") {
		if name == "" {
			continue
		}
		files = append(files, name)
		if info, err := os.Stat(filepath.Join(e.gitDir, name)); err == nil {
			totalBytes += info.Size()
		}
	}
	return files, totalBytes, nil
}

// listTreeFiles lists the blob entries of the snapshot commit's tree, with blob
// sizes from `git ls-tree --long` (submodules and other non-blobs are skipped).
func (e *engine) listTreeFiles() (files []string, totalBytes int64, err error) {
	out, err := runGit(e.gitDir, "ls-tree", "-r", "-z", "--long", e.snapshot)
	if err != nil {
		return nil, 0, fmt.Errorf("git ls-tree %s: %w", e.snapshot, err)
	}
	// Each NUL-terminated entry is "<mode> <type> <object> <size>\t<path>".
	for _, ent := range strings.Split(string(out), "\x00") {
		if ent == "" {
			continue
		}
		tab := strings.IndexByte(ent, '\t')
		if tab < 0 {
			continue
		}
		meta, path := strings.Fields(ent[:tab]), ent[tab+1:]
		if len(meta) < 4 || meta[1] != "blob" {
			continue // skip trees, submodules (commit), etc.
		}
		files = append(files, path)
		if n, err := strconv.ParseInt(meta[3], 10, 64); err == nil {
			totalBytes += n
		}
	}
	return files, totalBytes, nil
}

// blame runs the worker pool over files. onFile is invoked once per
// successfully blamed file with the number of lines counted in it; it must be
// safe to call from multiple goroutines. It returns the merged tally (sorted)
// and the number of skipped files.
func (e *engine) blame(files []string, onFile func(lines int)) ([]contrib, int, error) {
	jobs := e.cfg.jobs
	if jobs > len(files) && len(files) > 0 {
		jobs = len(files)
	}
	if jobs < 1 {
		jobs = 1
	}

	fileCh := make(chan string)
	var skipped int64
	partials := make([]map[string]*contrib, jobs)

	var wg sync.WaitGroup
	for w := 0; w < jobs; w++ {
		wg.Add(1)
		local := map[string]*contrib{}
		partials[w] = local
		go func(local map[string]*contrib) {
			defer wg.Done()
			for f := range fileCh {
				lines, err := e.blameFile(f, local)
				if err != nil {
					atomic.AddInt64(&skipped, 1)
					if onFile != nil {
						onFile(0)
					}
					continue
				}
				if onFile != nil {
					onFile(lines)
				}
			}
		}(local)
	}
	for _, f := range files {
		fileCh <- f
	}
	close(fileCh)
	wg.Wait()

	// Merge per-worker maps, applying alias canonicalization.
	merged := map[string]*contrib{}
	for _, local := range partials {
		for _, c := range local {
			email := e.canonical(c.Email)
			m, ok := merged[email]
			if !ok {
				m = &contrib{Email: email, Name: c.Name}
				merged[email] = m
			}
			m.Lines += c.Lines
			if m.Name == "" {
				m.Name = c.Name
			}
		}
	}

	result := make([]contrib, 0, len(merged))
	for _, c := range merged {
		result = append(result, *c)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Lines != result[j].Lines {
			return result[i].Lines > result[j].Lines
		}
		return result[i].Email < result[j].Email
	})
	return result, int(skipped), nil
}

// blameFile blames a single file and accumulates its per-email line counts into
// local. It returns the number of lines counted in the file.
func (e *engine) blameFile(file string, local map[string]*contrib) (int, error) {
	args := []string{
		"-c", "core.preloadIndex=true",
		"-c", "core.commitGraph=true",
		"-C", e.gitDir,
		"blame", "--incremental", "-w",
	}
	if e.cfg.followMoves {
		args = append(args, "-M", "-C")
	}
	if e.snapshot != "" {
		args = append(args, e.snapshot)
	}
	args = append(args, "--", file)

	cmd := exec.Command("git", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	cmd.Stderr = nil // discard; failures surface via exit code
	if err := cmd.Start(); err != nil {
		return 0, err
	}

	shaLines := map[string]int{}
	shaInfo := map[string]*commitInfo{}
	var cur string

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if m := headerRE.FindStringSubmatch(line); m != nil {
			cur = line[:40]
			n, _ := strconv.Atoi(m[1])
			shaLines[cur] += n
			if _, ok := shaInfo[cur]; !ok {
				shaInfo[cur] = &commitInfo{}
			}
			continue
		}
		if cur == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "author-mail "):
			mail := strings.TrimPrefix(line, "author-mail ")
			shaInfo[cur].email = strings.Trim(mail, "<>")
		case strings.HasPrefix(line, "author "):
			shaInfo[cur].name = strings.TrimPrefix(line, "author ")
		}
	}
	if err := sc.Err(); err != nil {
		_ = cmd.Wait()
		return 0, err
	}
	if err := cmd.Wait(); err != nil {
		return 0, err
	}

	total := 0
	for sha, n := range shaLines {
		info := shaInfo[sha]
		email := info.email
		if email == "" {
			email = "<unknown>"
		}
		c, ok := local[email]
		if !ok {
			c = &contrib{Email: email, Name: info.name}
			local[email] = c
		}
		c.Lines += n
		if c.Name == "" {
			c.Name = info.name
		}
		total += n
	}
	return total, nil
}

// canonical maps an email to its alias target, if any.
func (e *engine) canonical(email string) string {
	if to, ok := e.aliases[strings.ToLower(email)]; ok {
		return to
	}
	return email
}

// ----- helpers --------------------------------------------------------------

// runGit runs a git subcommand in dir and returns its stdout.
func runGit(dir string, args ...string) ([]byte, error) {
	full := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if stderr.Len() > 0 {
			return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// loadAliases parses an email alias file. Each non-empty, non-comment line is
// "canonical@x = alt1@y, alt2@z"; the canonical address also maps to itself.
func loadAliases(path string) (map[string]string, error) {
	if path == "" {
		return map[string]string{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading aliases %q: %w", path, err)
	}
	out := map[string]string{}
	for n, raw := range strings.Split(string(data), "\n") {
		line := raw
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		canon, rest, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("aliases %q line %d: expected 'canonical = alt, alt'", path, n+1)
		}
		canon = strings.ToLower(strings.TrimSpace(canon))
		if canon == "" {
			return nil, fmt.Errorf("aliases %q line %d: empty canonical email", path, n+1)
		}
		out[canon] = canon
		for _, alt := range strings.Split(rest, ",") {
			alt = strings.ToLower(strings.TrimSpace(alt))
			if alt != "" {
				out[alt] = canon
			}
		}
	}
	return out, nil
}

// isTerminal reports whether f is an interactive terminal. go-isatty correctly
// distinguishes a real TTY from character devices like /dev/null.
func isTerminal(f *os.File) bool {
	return isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd())
}
