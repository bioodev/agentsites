package gitea

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// Cancelar debe cortar también a git-remote-http: si no, el deploy no termina.
func TestAdversarioClonColgadoSeCancela(t *testing.T) {
	soltar := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-soltar }))
	defer srv.Close()
	defer close(soltar)

	c, err := New(ClientOptions{Token: "x", WebURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	fin := make(chan error, 1)
	go func() {
		_, err := c.Clone(ctx, CloneOptions{URL: srv.URL + "/a.git", DestDir: filepath.Join(t.TempDir(), "d")})
		fin <- err
	}()
	select {
	case err := <-fin:
		if err == nil {
			t.Fatal("quiero error")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("el clon siguió tras cancelar")
	}
}
