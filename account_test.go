package main

import (
	"bytes"
	"errors"
	"math/big"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestConsoleCredentialsAreEncryptedAndPreserved(t *testing.T) {
	s := testStore(t)
	first := saveProfile(t, s, "work", "model-api-key")
	if err := s.setAccount(t.Context(), first, 42, "console-system-token"); err != nil {
		t.Fatal(err)
	}
	current := loadStore(t, s).Profiles[0]
	if current.ConsoleUserID != 42 || current.ConsoleToken == "" || current.EncryptedKey != first.EncryptedKey {
		t.Fatal("account setup changed the model key")
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("console-system-token")) || bytes.Contains(data, []byte("model-api-key")) {
		t.Fatal("plaintext secret persisted")
	}
	token, err := decryptKey(current.ConsoleToken)
	if err != nil || string(token) != "console-system-token" {
		t.Fatal("console token round trip failed")
	}
	clear(token)
	if err := s.setAccount(t.Context(), first, 7, "other-token"); !errors.Is(err, errProfileChanged) {
		t.Fatal("stale account update accepted")
	}
	if err := s.setAccount(t.Context(), current, 0, "other-token"); err == nil {
		t.Fatal("invalid user ID accepted")
	}
	if err := s.save(t.Context(), "work", "new-model-key", &current); err != nil {
		t.Fatal(err)
	}
	updated := loadStore(t, s).Profiles[0]
	if updated.ConsoleToken != current.ConsoleToken || updated.ConsoleUserID != current.ConsoleUserID {
		t.Fatal("model key replacement removed console credentials")
	}
}

func TestConsoleAccountQuotaUsesSeparateCredentials(t *testing.T) {
	for _, accountQuota := range []string{"0", "1500000"} {
		t.Run(accountQuota, func(t *testing.T) {
			item := fakeProfile(t, "work")
			item.ConsoleToken, _ = encryptKey("synthetic-console-token")
			item.ConsoleUserID = 42
			client := newBalanceClient()
			client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "agentrouter.org" || r.URL.Scheme != "https" {
					t.Error("unexpected secret destination")
				}
				if r.URL.Path == "/api/user/self" {
					if r.Header.Get("Authorization") != "Bearer synthetic-console-token" || r.Header.Get("New-Api-User") != "42" {
						t.Error("wrong console credentials")
					}
					return apiResponse(200, `{"success":true,"data":{"quota":`+accountQuota+`}}`), nil
				}
				if r.Header.Get("Authorization") != "Bearer sk-synthetic-balance-key" || r.Header.Get("New-Api-User") != "" {
					t.Error("console credentials sent to the model-key endpoint")
				}
				return apiResponse(200, `{"code":true,"data":{"total_available":500000,"unlimited_quota":false}}`), nil
			})
			result := client.usage(t.Context(), item)
			if !result.OK || result.Account == nil || result.Account.Num().String() != accountQuota || !result.AccountConfigured {
				t.Fatal("account quota was not returned")
			}
			if strings.Contains(result.details(big.NewRat(500000, 1)), "synthetic-console-token") {
				t.Fatal("console token leaked")
			}
		})
	}
}

func TestRejectedConsoleTokenKeepsKeyQuota(t *testing.T) {
	item := fakeProfile(t, "work")
	item.ConsoleToken, _ = encryptKey("do-not-print-console-token")
	item.ConsoleUserID = 7
	client := newBalanceClient()
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/user/self" {
			return apiResponse(200, `{"success":false,"message":"do-not-print-console-token"}`), nil
		}
		return apiResponse(200, `{"code":true,"data":{"total_available":10,"unlimited_quota":false}}`), nil
	})
	result := client.usage(t.Context(), item)
	if !result.OK || result.Account != nil || result.AccountProblem == "" {
		t.Fatal("account failure discarded valid key quota")
	}
	if strings.Contains(result.details(nil), "do-not-print-console-token") {
		t.Fatal("provider error leaked a credential")
	}
}
