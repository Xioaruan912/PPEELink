package utils

import (
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type sourceTransport func(*http.Request) (*http.Response, error)

func (t sourceTransport) RoundTrip(req *http.Request) (*http.Response, error) { return t(req) }
func TestConcurrentSourceReadsShareOnlyIdenticalAuthorization(t *testing.T) {
	const target = "https://upstream.example.test/feed?variant=one"
	started := make(chan bool, 4)
	release := make(chan struct{})
	s := newSourceReader(&http.Client{Transport: sourceTransport(func(r *http.Request) (*http.Response, error) {
		started <- true
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("fixture"))}, nil
	})}, 3)
	got := make(chan error, 4)
	get := func(scope, url string) { _, err := s.get(context.Background(), scope, url); got <- err }
	go get("first", target)
	<-started
	go get("first", target)
	// Observe the joined waiter without relying on time.Sleep ordering.
	key := sha256.Sum256([]byte("first\x00" + target))
	deadline := time.After(2 * time.Second)
	for {
		s.mu.Lock()
		joined := s.active[key] != nil && s.active[key].refs == 2
		s.mu.Unlock()
		if joined {
			break
		}
		select {
		case <-deadline:
			t.Fatal("second caller did not join")
		case <-time.After(time.Millisecond):
		}
	}
	go get("second", target)
	<-started
	go get("first", target+"2")
	<-started
	if _, err := s.get(context.Background(), "distinct", target); err == nil {
		t.Fatal("distinct requests exceeded parallel limit")
	}
	select {
	case <-started:
		t.Fatal("extra identical upstream read")
	default:
	}
	close(release)
	for range 4 {
		if err := <-got; err != nil {
			t.Fatal(err)
		}
	}
	// No settled result is reused by a later request.
	if _, err := s.get(context.Background(), "first", target); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	default:
		t.Fatal("unexpected response cache")
	}
}
func TestSourceStatusLimitAndPartialDataAreNotUsed(t *testing.T) {
	for _, tt := range []struct {
		code   int
		length int64
	}{{404, 12}, {206, 12}, {200, SubscriptionSourceLimit + 1}} {
		s := newSourceReader(&http.Client{Transport: sourceTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tt.code, ContentLength: tt.length, Body: io.NopCloser(strings.NewReader("unused"))}, nil
		})}, 1)
		if _, err := s.get(context.Background(), "scope", "https://source.example.test/feed"); err == nil {
			t.Fatal("accepted incomplete/failed/oversized source", tt)
		}
	}
	if _, err := ReadSubscriptionBytes(strings.NewReader(strings.Repeat("a", SubscriptionSourceLimit+1))); err == nil {
		t.Fatal("accepted unknown-length oversized body")
	}
}
func TestLastSourceWaiterCancelsWorker(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	s := newSourceReader(&http.Client{Transport: sourceTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		close(stopped)
		return nil, r.Context().Err()
	})}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	go s.get(ctx, "scope", "https://source.example.test/feed")
	<-started
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("worker continued after cancellation")
	}
}
