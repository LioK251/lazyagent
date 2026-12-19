package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

type loginResult struct {
	CheckedIn *bool
}

func (c *balanceClient) login(ctx context.Context, item profile) (loginResult, error) {
	ctx, cancel := context.WithTimeout(ctx, balanceTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return loginResult{}, err
	}
	password, err := decryptSecret(item.LoginPassword)
	if err != nil {
		return loginResult{}, errors.New("login password cannot be decrypted")
	}
	defer clear(password)
	if err := validateLogin(item.LoginUsername, string(password), item.ConsoleUserID); err != nil || item.LoginUsername == "" {
		return loginResult{}, errors.New("login credentials or account user ID are invalid")
	}
	payload, err := json.Marshal(struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}{item.LoginUsername, string(password)})
	if err != nil {
		return loginResult{}, errors.New("could not prepare login request")
	}
	defer clear(payload)
	scoped, err := c.withProfileProxy(item)
	if err != nil {
		return loginResult{}, err
	}
	if scoped != c {
		defer scoped.http.CloseIdleConnections()
	}
	body, err := scoped.requestAPI(ctx, http.MethodPost, "/api/user/login", "", 0, payload)
	if err != nil {
		if ctx.Err() != nil {
			return loginResult{}, ctx.Err()
		}
		return loginResult{}, err
	}
	defer clear(body)
	var data struct {
		ID        int64 `json:"id"`
		CheckedIn *bool `json:"checked_in"`
	}
	if err := decodeAPI(body, &data); err != nil {
		var failure *balanceError
		if errors.As(err, &failure) && failure.reason == "provider rejected the balance request" {
			return loginResult{}, errors.New("AgentRouter login rejected; check username and password or sign in on the website")
		}
		return loginResult{}, errors.New("unexpected login response")
	}
	if data.ID <= 0 || data.ID != item.ConsoleUserID {
		return loginResult{}, errors.New("login account does not match the configured user ID")
	}
	return loginResult{CheckedIn: data.CheckedIn}, nil
}
