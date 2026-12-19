package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

type loginAttempt struct {
	result loginResult
	err    error
}

type loginReady struct {
	item    profile
	attempt loginAttempt
}

type loginBatch struct {
	done     chan struct{}
	attempts []loginReady
	reported bool
}

func (a *app) startLogins(ctx context.Context, items []profile) *loginBatch {
	batch := &loginBatch{done: make(chan struct{})}
	for _, item := range items {
		if a.pendingLogin(item) {
			batch.attempts = append(batch.attempts, loginReady{item: item})
		}
	}
	if len(batch.attempts) == 0 {
		return nil
	}
	go func() {
		defer close(batch.done)
		var group sync.WaitGroup
		workers := min(3, len(batch.attempts))
		for worker := range workers {
			group.Go(func() {
				for i := worker; i < len(batch.attempts) && ctx.Err() == nil; i += workers {
					entry := &batch.attempts[i]
					result, err := a.client.login(ctx, entry.item)
					entry.attempt = loginAttempt{result, err}
				}
			})
		}
		group.Wait()
	}()
	return batch
}

func (batch *loginBatch) wait(ctx context.Context) error {
	select {
	case <-batch.done:
	case <-ctx.Done():
	}
	return ctx.Err()
}

func (a *app) finishLogins(batch *loginBatch) (string, bool) {
	batch.reported = true
	var collected, unawarded, unknown, failed int
	for _, entry := range batch.attempts {
		a.rememberLogin(entry.item, entry.attempt)
		switch checked := entry.attempt.result.CheckedIn; {
		case entry.attempt.err != nil:
			failed++
		case checked == nil:
			unknown++
		case *checked:
			collected++
		default:
			unawarded++
		}
	}
	if len(batch.attempts) == 1 {
		entry := batch.attempts[0]
		return entry.item.Name + ": " + entry.attempt.message(), failed == 0
	}
	return fmt.Sprintf("Daily bonuses: %d collected · %d no award · %d unknown · %d failed", collected, unawarded, unknown, failed), failed < len(batch.attempts)
}

func (r loginAttempt) message() string {
	if r.err != nil {
		return "Daily bonus login unavailable: " + r.err.Error()
	}
	if r.result.CheckedIn == nil {
		return "Logged in; bonus status not reported."
	}
	if *r.result.CheckedIn {
		return "Bonus collected."
	}
	return "Logged in; no bonus awarded."
}

func (a *app) pendingLogin(item profile) bool {
	_, done := a.logins[item]
	return item.LoginUsername != "" && !done
}

func (a *app) rememberLogin(item profile, attempt loginAttempt) {
	if errors.Is(attempt.err, context.Canceled) {
		return
	}
	if a.logins == nil {
		a.logins = make(map[profile]loginAttempt)
	}
	a.logins[item] = attempt
	if attempt.err == nil {
		delete(a.balances, item.Name)
	}
}

func (a *app) tryLogin(ctx context.Context, item profile) loginAttempt {
	if cached, done := a.logins[item]; done {
		return cached
	}
	result, err := a.client.login(ctx, item)
	attempt := loginAttempt{result, err}
	a.rememberLogin(item, attempt)
	return attempt
}

func (a *app) configureLogin(ctx context.Context, name string) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	i := p.find(name)
	if i < 0 {
		return errNoProfile
	}
	item := p.Profiles[i]
	a.refreshHeader(p)
	if item.ConsoleUserID <= 0 {
		return errors.New("set up the account user ID first with lazy account <name>")
	}
	username, err := a.ui.inputField(ctx, "AgentRouter username", "Use the username from Personal Settings. Empty input disables automatic login.", false, func(value string) error {
		if value == "" {
			return nil
		}
		return validateLoginUsername(value)
	})
	if err != nil {
		return err
	}
	if username == "" {
		if err := a.store.setLogin(ctx, item, "", ""); err != nil {
			return err
		}
		a.ui.report("Daily bonus login disabled for " + item.Name + ".")
		return nil
	}
	password, err := a.ui.inputPassword(ctx, "AgentRouter password", "Use the password set on AgentRouter. Input is hidden.")
	if err != nil {
		return err
	}
	defer func() { password = "" }()
	loginProfile := item
	loginProfile.LoginUsername = username
	loginProfile.LoginPassword, err = encryptSecret(password)
	if err != nil {
		return err
	}
	result, err := a.client.login(ctx, loginProfile)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errAborted
	}
	if err := a.store.setLogin(ctx, item, username, password); err != nil {
		return err
	}
	p, err = a.store.load(ctx)
	if err != nil {
		return err
	}
	if i := p.find(item.Name); i >= 0 {
		saved := p.Profiles[i]
		if saved.LoginUsername == username && saved.ConsoleUserID == item.ConsoleUserID {
			savedPassword, err := decryptSecret(saved.LoginPassword)
			if err == nil && string(savedPassword) == password {
				a.rememberLogin(saved, loginAttempt{result: result})
			}
			clear(savedPassword)
		}
	}
	a.ui.report("Daily bonus login saved for " + item.Name + ". " + (loginAttempt{result: result}).message())
	if a.ui.inMenu && a.ui.plain {
		return a.balance(ctx, item.Name)
	}
	return nil
}
