package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ----- messages between the work goroutine and the model -------------------

type scanDoneMsg struct {
	files int
	bytes int64
}

type fileProgressMsg struct {
	lines int
}

type doneMsg struct {
	contribs []contrib
	skipped  int
	err      error
}

// tickMsg drives the live elapsed/ETA/throughput readouts.
type tickMsg time.Time

func tick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// ----- styles ---------------------------------------------------------------

var (
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("63"))
	labelStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	valueStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("255")).Bold(true)
	boxStyle   = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("63")).
			Padding(0, 1)
)

// ----- model ----------------------------------------------------------------

type phase int

const (
	phaseScanning phase = iota
	phaseBlaming
	phaseDone
)

type tuiModel struct {
	eng   *engine
	spin  spinner.Model
	prog  progress.Model
	phase phase

	start      time.Time
	totalFiles int
	totalBytes int64
	doneFiles  int
	totalLines int64

	contribs []contrib
	skipped  int
	err      error
	aborted  bool
	width    int
}

func newTUIModel(eng *engine) tuiModel {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("63"))
	pr := progress.New(progress.WithDefaultGradient(), progress.WithWidth(40))
	return tuiModel{eng: eng, spin: sp, prog: pr, phase: phaseScanning, start: time.Now()}
}

func (m tuiModel) Init() tea.Cmd {
	return tea.Batch(m.spin.Tick, tick())
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		w := msg.Width - 8
		if w > 60 {
			w = 60
		}
		if w > 0 {
			m.prog.Width = w
		}
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q", "esc":
			m.aborted = true
			return m, tea.Quit
		}
		return m, nil

	case scanDoneMsg:
		m.phase = phaseBlaming
		m.totalFiles = msg.files
		m.totalBytes = msg.bytes
		return m, nil

	case fileProgressMsg:
		m.doneFiles++
		m.totalLines += int64(msg.lines)
		var cmd tea.Cmd
		if m.totalFiles > 0 {
			cmd = m.prog.SetPercent(float64(m.doneFiles) / float64(m.totalFiles))
		}
		return m, cmd

	case doneMsg:
		m.phase = phaseDone
		m.contribs = msg.contribs
		m.skipped = msg.skipped
		m.err = msg.err
		return m, tea.Quit

	case tickMsg:
		if m.phase == phaseDone {
			return m, nil
		}
		return m, tick()

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case progress.FrameMsg:
		pm, cmd := m.prog.Update(msg)
		m.prog = pm.(progress.Model)
		return m, cmd
	}
	return m, nil
}

func (m tuiModel) View() string {
	if m.phase == phaseDone {
		return "" // final results are printed to stdout by main
	}

	var b strings.Builder
	b.WriteString(titleStyle.Render("git-contrib") + "  " + labelStyle.Render(m.eng.gitDir) + "\n\n")

	if m.phase == phaseScanning {
		b.WriteString(m.spin.View() + " Scanning repository…\n")
		return b.String()
	}

	// Config panel.
	cfg := m.eng.cfg
	aliases := "none"
	if cfg.aliasesFile != "" {
		aliases = cfg.aliasesFile
	}
	top := "all"
	if cfg.top > 0 {
		top = fmt.Sprintf("%d", cfg.top)
	}
	out := "table"
	if cfg.jsonOut {
		out = "json"
	}
	configLines := []string{
		kv("snapshot", m.eng.asOf),
		kv("workers", fmt.Sprintf("%d", cfg.jobs)),
		kv("follow-moves", boolStr(cfg.followMoves)),
		kv("aliases", aliases),
		kv("top", top),
		kv("output", out),
	}
	b.WriteString(boxStyle.Render(strings.Join(configLines, "\n")) + "\n\n")

	// Live stats.
	elapsed := time.Since(m.start)
	var rateFiles, rateLines float64
	if s := elapsed.Seconds(); s > 0 {
		rateFiles = float64(m.doneFiles) / s
		rateLines = float64(m.totalLines) / s
	}
	eta := "—"
	if m.doneFiles > 0 && m.doneFiles < m.totalFiles {
		remaining := time.Duration(float64(m.totalFiles-m.doneFiles)/rateFiles) * time.Second
		eta = fmtDuration(remaining)
	}

	b.WriteString(m.prog.View() + "\n\n")
	statLines := []string{
		kv("files", fmt.Sprintf("%s / %s", commas(int64(m.doneFiles)), commas(int64(m.totalFiles)))),
		kv("lines counted", commas(m.totalLines)),
		kv("repo size", fmtBytes(m.totalBytes)),
		kv("elapsed", fmtDuration(elapsed)),
		kv("eta", eta),
		kv("throughput", fmt.Sprintf("%.0f files/s · %s lines/s", rateFiles, commas(int64(rateLines)))),
	}
	b.WriteString(strings.Join(statLines, "\n") + "\n\n")
	b.WriteString(labelStyle.Render("press q to abort") + "\n")
	return b.String()
}

func kv(label, value string) string {
	return labelStyle.Render(fmt.Sprintf("%-14s", label+":")) + " " + valueStyle.Render(value)
}

func boolStr(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// runWithTUI runs the engine while displaying the Bubble Tea dashboard on
// stderr, returning the final tally.
func runWithTUI(eng *engine) ([]contrib, int, error) {
	m := newTUIModel(eng)
	p := tea.NewProgram(m, tea.WithOutput(os.Stderr))

	go func() {
		files, totalBytes, err := eng.listFiles()
		if err != nil {
			p.Send(doneMsg{err: err})
			return
		}
		p.Send(scanDoneMsg{files: len(files), bytes: totalBytes})
		var counted int64
		contribs, skipped, err := eng.blame(files, func(lines int) {
			atomic.AddInt64(&counted, int64(lines))
			p.Send(fileProgressMsg{lines: lines})
		})
		p.Send(doneMsg{contribs: contribs, skipped: skipped, err: err})
	}()

	finalModel, err := p.Run()
	if err != nil {
		return nil, 0, err
	}
	fm := finalModel.(tuiModel)
	if fm.aborted {
		return nil, 0, errors.New("aborted")
	}
	return fm.contribs, fm.skipped, fm.err
}
