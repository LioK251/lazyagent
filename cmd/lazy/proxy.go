package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
)

var errProxyURL = errors.New("use an HTTP or HTTPS proxy URL such as http://127.0.0.1:7890, with an optional username and password")

func parseProxyURL(value string) (*url.URL, error) {
	if validateKey(value) != nil {
		return nil, errProxyURL
	}
	u, err := url.Parse(value)
	if err != nil {
		return nil, errProxyURL
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errProxyURL
	}
	if port := u.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return nil, errProxyURL
		}
	}
	return u, nil
}

func (p profile) proxy() (*url.URL, error) {
	if p.ProxyURL == "" {
		return nil, nil
	}
	value, err := decryptKey(p.ProxyURL)
	if err != nil {
		return nil, err
	}
	defer clear(value)
	return parseProxyURL(string(value))
}

func proxyEnvironment(env []string, proxy *url.URL) []string {
	if proxy == nil {
		return env
	}
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"} {
		value := proxy.String()
		if name == "NO_PROXY" {
			value = ""
		}
		env = replaceEnv(env, name, value)
		if runtime.GOOS != "windows" {
			env = replaceEnv(env, strings.ToLower(name), value)
		}
	}
	return env
}

func loopbackNoProxyEnvironment(env []string) []string {
	value := "127.0.0.1,localhost"
	env = replaceEnv(env, "NO_PROXY", value)
	if runtime.GOOS != "windows" {
		env = replaceEnv(env, "no_proxy", value)
	}
	return env
}

func (s store) setProxy(ctx context.Context, previous profile, value string) error {
	encrypted := ""
	if value != "" {
		if _, err := parseProxyURL(value); err != nil {
			return err
		}
		var err error
		encrypted, err = encryptKey(value)
		if err != nil {
			return err
		}
	}
	return s.update(ctx, func(p *profiles) error {
		i := p.find(previous.Name)
		if i < 0 || p.Profiles[i] != previous {
			return errProfileChanged
		}
		p.Profiles[i].ProxyURL = encrypted
		return nil
	})
}

func (c *balanceClient) withProfileProxy(item profile) (*balanceClient, error) {
	proxy, err := item.proxy()
	if err != nil {
		return nil, errors.New("profile proxy cannot be decrypted")
	}
	if proxy == nil {
		return c, nil
	}
	transport, ok := c.http.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("could not configure the profile proxy")
	}
	transport = transport.Clone()
	transport.Proxy = http.ProxyURL(proxy)
	client := *c.http
	client.Transport = transport
	return &balanceClient{http: &client, slots: c.slots}, nil
}

func (a *app) setProxy(ctx context.Context, name string) error {
	p, err := a.store.load(ctx)
	if err != nil {
		return err
	}
	i := p.find(name)
	if i < 0 {
		return errNoProfile
	}
	a.refreshHeader(p)
	value, err := a.ui.inputField(ctx, "Proxy for "+p.Profiles[i].Name, "HTTP(S) URL, e.g. http://127.0.0.1:7890. Empty restores your terminal's proxy settings.", true, func(value string) error {
		if value == "" {
			return nil
		}
		_, err := parseProxyURL(value)
		return err
	})
	if err != nil {
		return err
	}
	err = a.store.setProxy(ctx, p.Profiles[i], value)
	cleared := value == ""
	value = ""
	if err != nil {
		return err
	}
	if !a.ui.inMenu {
		if cleared {
			a.ui.report("Proxy cleared for " + p.Profiles[i].Name + ".")
		} else {
			a.ui.report("Proxy saved for " + p.Profiles[i].Name + ".")
		}
	}
	return nil
}
