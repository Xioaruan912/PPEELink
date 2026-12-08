package utils

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

// Share only concurrent GETs. A credential-bearing URL and its authorization
// scope must match byte-for-byte. Nothing is cached across requests.
const SubscriptionSourceLimit = 16 << 20

type sourceFlight struct {
	done   chan struct{}
	data   []byte
	err    error
	refs   int
	cancel context.CancelFunc
}
type sourceReader struct {
	client *http.Client
	mu     sync.Mutex
	active map[[32]byte]*sourceFlight
	slots  chan struct{}
}

func newSourceReader(client *http.Client, parallel int) *sourceReader {
	return &sourceReader{client: client, active: make(map[[32]byte]*sourceFlight), slots: make(chan struct{}, parallel)}
}

var subscriptionSources = func() *sourceReader {
	client := SafeHTTPClient(20 * time.Second)
	// Dial the destination itself so every hop is checked by SafeHTTPClient.
	client.Transport.(*http.Transport).Proxy = nil
	return newSourceReader(client, 8)
}()

func FetchSubscriptionSource(ctx context.Context, scope, rawURL string) ([]byte, error) {
	return subscriptionSources.get(ctx, scope, rawURL)
}
func (s *sourceReader) get(ctx context.Context, scope, rawURL string) ([]byte, error) {
	if ValidateOutboundURL(rawURL) != nil {
		return nil, errors.New("上游地址不可用")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope == "" { // Caller lacks an authorization scope: bound, but never coalesce.
		select {
		case s.slots <- struct{}{}:
		default:
			return nil, errors.New("上游请求繁忙，请稍后重试")
		}
		defer func() { <-s.slots }()
		run, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return s.read(run, rawURL)
	}
	key := sha256.Sum256([]byte(scope + "\x00" + rawURL))
	s.mu.Lock()
	f := s.active[key]
	if f == nil {
		select {
		case s.slots <- struct{}{}:
		default:
			s.mu.Unlock()
			return nil, errors.New("上游请求繁忙，请稍后重试")
		}
		run, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		f = &sourceFlight{done: make(chan struct{}), cancel: cancel}
		s.active[key] = f
		go func(f *sourceFlight) {
			defer cancel()
			data, err := s.read(run, rawURL)
			s.mu.Lock()
			f.data, f.err = data, err
			if s.active[key] == f {
				delete(s.active, key)
			}
			<-s.slots
			close(f.done)
			s.mu.Unlock()
		}(f)
	}
	f.refs++
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.data, f.err // immutable bytes
	case <-ctx.Done():
		s.mu.Lock()
		f.refs--
		if f.refs == 0 && s.active[key] == f {
			delete(s.active, key)
			f.cancel()
		}
		s.mu.Unlock()
		return nil, ctx.Err()
	}
}
func (s *sourceReader) read(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("上游地址不可用")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("上游请求失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("上游未返回完整内容")
	}
	if resp.ContentLength > SubscriptionSourceLimit {
		return nil, errors.New("上游内容过大")
	}
	return ReadSubscriptionBytes(resp.Body)
}
func ReadSubscriptionBytes(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, SubscriptionSourceLimit+1))
	if err != nil || len(data) > SubscriptionSourceLimit || len(data) == 0 {
		return nil, errors.New("订阅输入为空、过大或不完整")
	}
	return data, nil
}
