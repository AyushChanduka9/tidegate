package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// HTTPApp talks to an application over local HTTP, or signals its process.
type HTTPApp struct {
	HealthURL string // empty: no probes, only reload answers count
	ReloadURL string // POST with ?key=...; an answer above 299 means "refused"
	PIDFile   string // used when ReloadURL is empty: SIGHUP to this process
	Client    *http.Client
}

func (a *HTTPApp) Healthy(ctx context.Context) error {
	if a.HealthURL == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.HealthURL, nil)
	if err != nil {
		return err
	}
	resp, err := a.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode > 299 {
		return fmt.Errorf("health URL answered %s", resp.Status)
	}
	return nil
}

func (a *HTTPApp) Reload(ctx context.Context, key string) error {
	switch {
	case a.ReloadURL != "":
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.ReloadURL+"?key="+url.QueryEscape(key), nil)
		if err != nil {
			return err
		}
		resp, err := a.Client.Do(req)
		if err != nil {
			return err // it may be restarting; the health probes decide
		}
		defer resp.Body.Close()
		if resp.StatusCode > 299 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			return fmt.Errorf("%w: %s", ErrRefused, strings.TrimSpace(string(msg)))
		}
	case a.PIDFile != "":
		b, err := os.ReadFile(a.PIDFile)
		if err != nil {
			return err
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			return err
		}
		p, err := os.FindProcess(pid)
		if err != nil {
			return err
		}
		return p.Signal(syscall.SIGHUP)
	}
	return nil // the application watches the file itself
}
