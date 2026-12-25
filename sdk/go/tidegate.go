// Package tidegate lets a Go application read config that a tidegate-agent
// keeps on the local disk, and tell the agent at once when it cannot use it.
//
//	client := tidegate.New("/var/lib/tidegate", "prod")
//	http.Handle("/tidegate/reload", client) // the agent's --reload-url
//	err := client.Watch("edge/bot-features", func(ctx context.Context, data []byte) error {
//		return proxy.LoadFeatures(data) // an error makes the agent go back
//	})
package tidegate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ErrNoConfig means there is no usable copy on this server. The application
// decides what that means: refuse to start, or run with built-in defaults.
var ErrNoConfig = errors.New("tidegate: no usable config on this server")

type Handler func(ctx context.Context, data []byte) error

type Client struct {
	root, env string

	mu       sync.Mutex
	handlers map[string]Handler
}

func New(root, env string) *Client {
	return &Client{root: root, env: env, handlers: map[string]Handler{}}
}

// Read returns the current content of a key.
func (c *Client) Read(key string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(c.root, c.env, strings.ReplaceAll(key, "/", "~"), "current"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoConfig
	}
	return b, err
}

// Watch calls h with the current content now, and again after every change.
// An error from the first call is returned. An error from a later one is sent
// to the agent, which goes back to the last known good version without waiting
// for a health probe.
func (c *Client) Watch(key string, h Handler) error {
	c.mu.Lock()
	c.handlers[key] = h
	c.mu.Unlock()
	return c.load(context.Background(), key)
}

func (c *Client) load(ctx context.Context, key string) error {
	c.mu.Lock()
	h := c.handlers[key]
	c.mu.Unlock()
	if h == nil {
		return nil
	}
	data, err := c.Read(key)
	if err != nil {
		return err
	}
	return h(ctx, data)
}

// ServeHTTP answers the agent's reload request. Serve it on localhost only.
func (c *Client) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	if err := c.load(r.Context(), r.URL.Query().Get("key")); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	fmt.Fprintln(w, "ok")
}
