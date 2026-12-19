package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
)

func TestMenuErrorNoticeExpiresAfterFiveSeconds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	item := fakeProfile(t, "work")
	u := &ui{inMenu: true, input: os.Stdin, output: io.Discard, width: 76}
	u.report("Error: AgentRouter login rejected; check username and password or sign in on the website")
	a := &app{ui: u, balances: map[string]cachedBalance{item.Name: {profile: item}}}
	m := a.newMenu(ctx, profiles{Profiles: []profile{item}}, []choice{{item.Name, 0}, {"Add key", -1}}, 0)
	program := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	done := make(chan error, 1)
	go func() { _, err := program.Run(); done <- err }()
	select {
	case <-time.After(5250 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal("menu deadline expired before notification check")
	}
	program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if u.notice != "" {
		t.Fatal("error notification remained after five seconds")
	}
}

func TestNoticeReplacementRejectsStaleAndEarlyTimers(t *testing.T) {
	u := &ui{inMenu: true, input: os.Stdin, output: io.Discard, width: 76}
	u.report("repeated notification")
	oldID := u.noticeID
	u.report("repeated notification")
	if u.expireNotice(noticeExpired{oldID, u.noticeDeadline.Add(time.Second)}) || u.notice == "" {
		t.Fatal("old timer cleared a replacement with the same message")
	}
	if u.expireNotice(noticeExpired{u.noticeID, u.noticeDeadline.Add(-time.Millisecond)}) {
		t.Fatal("notice expired before its deadline")
	}
	if !u.expireNotice(noticeExpired{u.noticeID, u.noticeDeadline}) || u.notice != "" {
		t.Fatal("current timer failed to clear notice")
	}
	u.report("new success notice")
	if u.notice == "" || u.noticeDeadline.Before(time.Now().Add(4900*time.Millisecond)) {
		t.Fatal("new notification did not receive its own five seconds")
	}
}

func TestMenuNoticeExpiryPreservesSelectionAndNewerNotice(t *testing.T) {
	u := &ui{inMenu: true, input: os.Stdin, output: io.Discard, width: 76}
	u.report("old error")
	item := fakeProfile(t, "work")
	a := &app{ui: u}
	m := a.newMenu(t.Context(), profiles{Profiles: []profile{item}}, []choice{{item.Name, 0}, {"Add key", -1}}, 0)
	m.form.Init()
	oldID := u.noticeID
	u.report("new success")
	m.group.Description(u.notice)
	updated, _ := m.Update(noticeExpired{oldID, u.noticeDeadline})
	m = updated.(menuModel)
	if !strings.Contains(m.View().Content, "new success") {
		t.Fatal("stale expiry changed the visible notice")
	}
	updated, _ = m.Update(noticeExpired{u.noticeID, u.noticeDeadline})
	m = updated.(menuModel)
	if strings.Contains(m.View().Content, "new success") || m.profileSelect.GetValue() != 0 || m.form.State != huh.StateNormal {
		t.Fatal("notice expiry did not erase text or changed menu input state")
	}
}

func TestModalNoticeExpiresWithoutChangingField(t *testing.T) {
	u := &ui{inMenu: true, input: os.Stdin, output: io.Discard, width: 76}
	u.report("Error: login rejected")
	value := "keep this input"
	form, group := u.makeForm(huh.NewInput().Title("Profile name").Value(&value))
	m := noticeForm{u, form, group}
	m.Init()
	if !strings.Contains(m.View().Content, "login rejected") {
		t.Fatal("modal did not show pending notification")
	}
	updated, _ := m.Update(noticeExpired{u.noticeID, u.noticeDeadline})
	m = updated.(noticeForm)
	if strings.Contains(m.View().Content, "login rejected") || value != "keep this input" || m.form.State != huh.StateNormal {
		t.Fatal("expiry did not erase modal notice or changed input")
	}
}

func TestRedirectedNotificationsRemainReadableWithoutDelay(t *testing.T) {
	var output bytes.Buffer
	u := &ui{plain: true, output: &output}
	start := time.Now()
	u.notify(t.Context(), "Error: login rejected")
	if time.Since(start) > time.Second || output.String() != "Error: login rejected\n" {
		t.Fatal("redirected notification was delayed or contained terminal erasure codes")
	}
}

func TestNotificationRowsIncludeWrapsAndUnicode(t *testing.T) {
	for _, tc := range []struct {
		message     string
		width, rows int
	}{
		{"", 10, 1}, {"short", 10, 1}, {"exactlyten", 10, 1},
		{"12345678901", 10, 2}, {"first\nsecond", 10, 2},
		{"first\n", 10, 2}, {"\n\n", 10, 3},
		{"密碼密碼", 6, 2}, {"\x1b[31mred\x1b[0m", 3, 1},
	} {
		if got := notificationRows(tc.message, tc.width); got != tc.rows {
			t.Fatalf("notification uses %d rows, want %d", got, tc.rows)
		}
	}
}
