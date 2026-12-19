package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

const noticeLifetime = 5 * time.Second

type noticeExpired struct {
	id uint64
	at time.Time
}

func (u *ui) setNotice(message string) {
	u.noticeID++
	u.notice = message
	u.noticeDeadline = time.Time{}
	if message != "" {
		u.noticeDeadline = time.Now().Add(noticeLifetime)
	}
}

func (u *ui) expireNotice(msg noticeExpired) bool {
	if msg.id != u.noticeID || u.notice == "" || msg.at.Before(u.noticeDeadline) {
		return false
	}
	u.setNotice("")
	return true
}

func (u *ui) noticeText() string {
	if !u.noticeDeadline.IsZero() {
		u.expireNotice(noticeExpired{u.noticeID, time.Now()})
	}
	return u.notice
}

func (u *ui) noticeExpiry() tea.Cmd {
	if u.noticeText() == "" {
		return nil
	}
	if u.noticeDeadline.IsZero() {
		u.setNotice(u.notice)
	}
	id := u.noticeID
	return tea.Tick(time.Until(u.noticeDeadline), func(at time.Time) tea.Msg {
		return noticeExpired{id, at}
	})
}

func (u *ui) notify(ctx context.Context, message string) {
	if u.inMenu && !u.plain {
		u.setNotice(message)
		return
	}
	output, ok := u.output.(*os.File)
	if !ok || !term.IsTerminal(output.Fd()) || !enableANSIOutput(output) {
		fmt.Fprintln(u.output, message)
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	width, _, err := term.GetSize(output.Fd())
	if err != nil || width < 2 {
		fmt.Fprintln(output, message)
		return
	}
	// Leave the final column free so every terminal agrees on the printed rows.
	message = ansi.Hardwrap(strings.ReplaceAll(message, "\r\n", "\n"), width-1, true)
	rows := notificationRows(message, width)
	fmt.Fprint(output, "\r", strings.ReplaceAll(message, "\n", "\r\n"), "\r\n")
	timer := time.NewTimer(noticeLifetime)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
	fmt.Fprintf(output, "\r\x1b[%dA\x1b[J", rows)
}

func notificationRows(message string, width int) int {
	rows := 0
	for _, line := range strings.Split(message, "\n") {
		rows += max(1, (ansi.StringWidth(line)+width-1)/width)
	}
	return rows
}

type noticeForm struct {
	ui    *ui
	form  *huh.Form
	group *huh.Group
}

func (m noticeForm) Init() tea.Cmd {
	return tea.Batch(m.form.Init(), m.ui.noticeExpiry())
}

func (m noticeForm) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if expired, ok := msg.(noticeExpired); ok {
		if m.ui.expireNotice(expired) {
			m.group.Description("")
		}
		return m, nil
	}
	updated, cmd := m.form.Update(msg)
	m.form = updated.(*huh.Form)
	if m.form.State != huh.StateNormal {
		return m, tea.Quit
	}
	return m, cmd
}

func (m noticeForm) View() tea.View {
	view := tea.NewView(m.form.View())
	view.AltScreen = true
	view.ReportFocus = true
	return view
}
