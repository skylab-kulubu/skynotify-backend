package keycloak

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A caller waits for another's token request no longer than its own context.
func TestATokenRequestThatHangsHoldsNobodyPastTheirContext(t *testing.T) {
	asked, release := make(chan struct{}, 1), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		asked <- struct{}{}
		<-release
	}))
	client := NewClient(server.URL+"/realms/e-skylab", "", "skynotify", "test")
	first := make(chan struct{})
	go func() {
		defer close(first)
		_, _ = client.GetUser(context.Background(), "a")
	}()
	t.Cleanup(func() { close(release); server.Close(); <-first })
	<-asked

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.GetUser(ctx, "b")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the context's", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the second caller still waits")
	}
}
