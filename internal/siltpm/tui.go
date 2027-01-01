package siltpm

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"
)

var tuiTabs = []string{"Tasks", "Board", "Ready", "Snaps", "Ops"}

type tuiModel struct {
	app     *App
	project *Project
	snaps   []vcsSnapshot
	ops     []OpRecord
	lane    string
	tip     string
	tab     int
	cursor  int
	width   int
	height  int
	status  string
	errMsg  string
}

func newTUIModel(a *App, p *Project) tuiModel {
	m := tuiModel{app: a, project: p, width: 90, height: 28}
	m.reload()
	return m
}

func (m *tuiModel) reload() {
	if p, err := m.app.resolve(); err == nil {
		m.project = p
	}
	if m.project.Root != "" {
		if br, err := vcsHead(m.project.Root); err == nil {
			m.lane = br
			m.tip = vcsBranchTip(m.project.Root, br)
		}
		if snaps, err := vcsListSnapshots(m.project.Root, "", "", 40); err == nil {
			m.snaps = snaps
		}
	}
	rows, err := m.app.db.Query("SELECT rev,at,summary FROM revisions WHERE project=? ORDER BY rev DESC LIMIT 40", m.project.ID)
	if err == nil {
		defer rows.Close()
		m.ops = nil
		for rows.Next() {
			var r OpRecord
			if rows.Scan(&r.Rev, &r.At, &r.Summary) == nil {
				m.ops = append(m.ops, r)
			}
		}
	}
}

func (m tuiModel) visibleTasks() []*Task {
	var out []*Task
	for _, t := range m.project.Tasks {
		if t.Deleted == nil {
			out = append(out, t)
		}
	}
	return out
}

func (m tuiModel) listLen() int {
	switch m.tab {
	case 0:
		return len(m.visibleTasks())
	case 2:
		return len(m.project.readyItems(time.Now(), ""))
	case 3:
		return len(m.snaps)
	case 4:
		return len(m.ops)
	default:
		return 0
	}
}

func (m tuiModel) selectedTask() *Task {
	switch m.tab {
	case 0:
		ts := m.visibleTasks()
		if m.cursor >= 0 && m.cursor < len(ts) {
			return ts[m.cursor]
		}
	case 2:
		rs := m.project.readyItems(time.Now(), "")
		if m.cursor >= 0 && m.cursor < len(rs) {
			return m.project.task(rs[m.cursor].ID)
		}
	}
	return nil
}

func (m tuiModel) Init() tea.Cmd { return nil }

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
	case tea.KeyMsg:
		m.errMsg = ""
		switch msg.String() {
		case "ctrl+c", "q":
			return m, tea.Quit
		case "tab", "l", "right":
			m.tab = (m.tab + 1) % len(tuiTabs)
			m.cursor = 0
		case "shift+tab", "h", "left":
			m.tab = (m.tab - 1 + len(tuiTabs)) % len(tuiTabs)
			m.cursor = 0
		case "1", "2", "3", "4", "5":
			m.tab = int(msg.String()[0] - '1')
			m.cursor = 0
		case "j", "down":
			if n := m.listLen(); n > 0 && m.cursor < n-1 {
				m.cursor++
			}
		case "k", "up":
			if m.cursor > 0 {
				m.cursor--
			}
		case "r":
			m.reload()
			m.status = "Refreshed"
		case "s":
			if t := m.selectedTask(); t != nil && t.State != "done" {
				t.State = "active"
				if err := m.app.save(m.project, "Started "+t.ID, nil); err != nil {
					m.errMsg = err.Error()
				} else {
					m.status = "Started " + t.ID
					m.reload()
				}
			}
		case "d":
			if t := m.selectedTask(); t != nil && t.State != "done" {
				if t.Check != "" {
					m.errMsg = "Task has a required check; use siltpm verify " + t.ID
				} else if b := m.project.blocked(t); b != "" {
					m.errMsg = t.ID + " blocked: " + b
				} else {
					now := time.Now()
					t.State = "done"
					t.Completed = &now
					if err := m.app.save(m.project, "Completed "+t.ID, nil); err != nil {
						m.errMsg = err.Error()
					} else {
						m.status = "Done " + t.ID
						m.reload()
					}
				}
			}
		case "u":
			if t := m.selectedTask(); t != nil && t.State == "done" {
				t.State = "ready"
				t.Completed = nil
				if err := m.app.save(m.project, "Reopened "+t.ID, nil); err != nil {
					m.errMsg = err.Error()
				} else {
					m.status = "Reopened " + t.ID
					m.reload()
				}
			}
		}
	}
	return m, nil
}

func (m tuiModel) View() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	activeTab := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Background(lipgloss.Color("57")).Padding(0, 1)
	inactiveTab := lipgloss.NewStyle().Foreground(lipgloss.Color("246")).Padding(0, 1)
	selStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Background(lipgloss.Color("237"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	errStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	okStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("114"))

	prog := m.project.progress()
	bar := ""
	if prog.Displayed != nil {
		bar = progressBar(*prog.Displayed, 12) + " "
	}
	laneInfo := ""
	if m.lane != "" {
		tip := m.tip
		if len(tip) > 12 {
			tip = tip[:12]
		}
		if tip == "" {
			tip = "empty"
		}
		laneInfo = dimStyle.Render(fmt.Sprintf("  ·  lane %s (%s)", m.lane, tip))
	}

	var b strings.Builder
	b.WriteString(titleStyle.Render("SILT · "+m.project.Name) + "  " + bar + prog.String() + laneInfo + "\n\n")

	var tabs []string
	for i, name := range tuiTabs {
		lbl := fmt.Sprintf("%d %s", i+1, name)
		if i == m.tab {
			tabs = append(tabs, activeTab.Render(lbl))
		} else {
			tabs = append(tabs, inactiveTab.Render(lbl))
		}
	}
	b.WriteString(strings.Join(tabs, " ") + "\n")
	b.WriteString(dimStyle.Render(strings.Repeat("─", max(40, min(m.width, 100)))) + "\n")

	switch m.tab {
	case 0: // Tasks
		ts := m.visibleTasks()
		if len(ts) == 0 {
			b.WriteString(dimStyle.Render("  No tasks yet. Add one with: siltpm add \"Title\"") + "\n")
		}
		for i, t := range ts {
			line := fmt.Sprintf("  %-5s %-9s %s", t.ID, m.project.status(t), t.Title)
			if i == m.cursor {
				b.WriteString(selStyle.Render("▸"+line[1:]) + "\n")
			} else {
				b.WriteString(line + "\n")
			}
		}
	case 1: // Kanban Board
		cols := map[string][]string{"READY": {}, "ACTIVE": {}, "REVIEW": {}, "BLOCKED": {}, "DONE": {}}
		for _, t := range m.visibleTasks() {
			if len(m.project.children(t.ID)) > 0 {
				continue
			}
			st := m.project.status(t)
			entry := t.ID + " " + t.Title
			switch {
			case slices.Contains([]string{"active", "running", "claimed"}, st):
				cols["ACTIVE"] = append(cols["ACTIVE"], entry)
			case slices.Contains([]string{"review", "failed"}, st):
				cols["REVIEW"] = append(cols["REVIEW"], entry)
			case st == "blocked":
				cols["BLOCKED"] = append(cols["BLOCKED"], entry)
			case st == "done":
				cols["DONE"] = append(cols["DONE"], entry)
			default:
				cols["READY"] = append(cols["READY"], entry)
			}
		}
		for _, col := range []string{"READY", "ACTIVE", "REVIEW", "BLOCKED", "DONE"} {
			items := cols[col]
			b.WriteString(fmt.Sprintf("\n  %s (%d)\n", titleStyle.Render(col), len(items)))
			if len(items) == 0 {
				b.WriteString(dimStyle.Render("    —") + "\n")
				continue
			}
			for _, it := range items {
				b.WriteString("    " + it + "\n")
			}
		}
	case 2: // Ready (Urgency)
		items := m.project.readyItems(time.Now(), "")
		if len(items) == 0 {
			b.WriteString(dimStyle.Render("  No ready tasks") + "\n")
		}
		for i, it := range items {
			why := ""
			if len(it.Reasons) > 0 {
				why = " (" + strings.Join(it.Reasons, ", ") + ")"
			}
			line := fmt.Sprintf("  %-5s %4.1f  %s%s", it.ID, it.Score, it.Title, why)
			if i == m.cursor {
				b.WriteString(selStyle.Render("▸"+line[1:]) + "\n")
			} else {
				b.WriteString(line + "\n")
			}
		}
	case 3: // Snaps (VCS)
		if len(m.snaps) == 0 {
			b.WriteString(dimStyle.Render("  No snapshots yet. Run: siltpm snap save \"msg\"") + "\n")
		}
		for i, s := range m.snaps {
			meta := s.Branch
			if s.Task != "" {
				meta += " · " + s.Task
			}
			if s.Agent != "" {
				meta += " · " + s.Agent
			}
			line := fmt.Sprintf("  %s  [%s]  %s", s.ID, meta, s.Message)
			if i == m.cursor {
				b.WriteString(selStyle.Render("▸"+line[1:]) + "\n")
			} else {
				b.WriteString(line + "\n")
			}
		}
	case 4: // Ops Log
		if len(m.ops) == 0 {
			b.WriteString(dimStyle.Render("  No recorded operations") + "\n")
		}
		for i, op := range m.ops {
			line := fmt.Sprintf("  r%-4d %s  %s", op.Rev, op.At, op.Summary)
			if i == m.cursor {
				b.WriteString(selStyle.Render("▸"+line[1:]) + "\n")
			} else {
				b.WriteString(line + "\n")
			}
		}
	}

	b.WriteString("\n" + dimStyle.Render(strings.Repeat("─", max(40, min(m.width, 100)))) + "\n")
	if t := m.selectedTask(); t != nil {
		details := fmt.Sprintf("%s  [%s]  priority=%s  weight=%g", t.ID, m.project.status(t), t.Priority, t.Weight)
		if t.Due != "" {
			details += "  due=" + t.Due
		}
		if len(t.After) > 0 {
			details += "  after=" + strings.Join(t.After, ",")
		}
		if t.Check != "" {
			details += "  check=" + t.Check
		}
		b.WriteString(details + "\n")
	}
	if m.errMsg != "" {
		b.WriteString(errStyle.Render("Error: "+m.errMsg) + "\n")
	} else if m.status != "" {
		b.WriteString(okStyle.Render(m.status) + "\n")
	}
	b.WriteString(dimStyle.Render("j/k move · tab/h/l/1-5 tabs · s start · d done · u reopen · r refresh · q quit"))
	return b.String()
}

func (a *App) tuiCommands(root *cobra.Command) {
	a.projectCommand(root, "tui", "Open interactive terminal UI (Tasks, Board, Ready, Snaps, Ops)", cobra.NoArgs, func(p *Project, c *cobra.Command, args []string) error {
		if err := a.refresh(p); err != nil {
			return err
		}
		m := newTUIModel(a, p)
		prog := tea.NewProgram(m, tea.WithAltScreen())
		_, err := prog.Run()
		return err
	})
}
