package tidegate

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestWatch(t *testing.T) {
	root := t.TempDir()
	c := New(root, "prod")
	var got string
	h := func(_ context.Context, b []byte) error {
		if string(b) == "bad" {
			return errors.New("cannot use this")
		}
		got = string(b)
		return nil
	}
	if err := c.Watch("a/b", h); !errors.Is(err, ErrNoConfig) {
		t.Fatalf("got %v", err)
	}
	dir := filepath.Join(root, "prod", "a~b")
	_ = os.MkdirAll(dir, 0o755)
	reload := func(content string) int {
		_ = os.WriteFile(filepath.Join(dir, "current"), []byte(content), 0o644)
		w := httptest.NewRecorder()
		c.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/?key=a/b", nil))
		return w.Code
	}
	if code := reload("one"); code != 200 || got != "one" {
		t.Fatalf("%d %q", code, got)
	}
	if code := reload("bad"); code != http.StatusUnprocessableEntity || got != "one" {
		t.Fatalf("%d %q", code, got)
	}
}
