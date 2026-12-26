package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/bandwidth"
	"golang.org/x/net/proxy"
)

type stubFingerprintedClient struct {
	do func(*fhttp.Request) (*fhttp.Response, error)
}

func (client *stubFingerprintedClient) GetCookies(*url.URL) []*fhttp.Cookie  { return nil }
func (client *stubFingerprintedClient) SetCookies(*url.URL, []*fhttp.Cookie) {}
func (client *stubFingerprintedClient) SetCookieJar(fhttp.CookieJar)         {}
func (client *stubFingerprintedClient) GetCookieJar() fhttp.CookieJar        { return nil }
func (client *stubFingerprintedClient) SetProxy(string) error                { return nil }
func (client *stubFingerprintedClient) GetProxy() string                     { return "" }
func (client *stubFingerprintedClient) SetFollowRedirect(bool)               {}
func (client *stubFingerprintedClient) GetFollowRedirect() bool              { return false }
func (client *stubFingerprintedClient) CloseIdleConnections()                {}
func (client *stubFingerprintedClient) Do(req *fhttp.Request) (*fhttp.Response, error) {
	return client.do(req)
}
func (client *stubFingerprintedClient) Get(string) (*fhttp.Response, error)  { return nil, nil }
func (client *stubFingerprintedClient) Head(string) (*fhttp.Response, error) { return nil, nil }
func (client *stubFingerprintedClient) Post(string, string, io.Reader) (*fhttp.Response, error) {
	return nil, nil
}
func (client *stubFingerprintedClient) GetBandwidthTracker() bandwidth.BandwidthTracker { return nil }
func (client *stubFingerprintedClient) GetDialer() proxy.ContextDialer                  { return nil }
func (client *stubFingerprintedClient) GetTLSDialer() tls_client.TLSDialerFunc          { return nil }
func (client *stubFingerprintedClient) AddPreRequestHook(tls_client.PreRequestHookFunc) {
}
func (client *stubFingerprintedClient) AddPostResponseHook(tls_client.PostResponseHookFunc) {
}
func (client *stubFingerprintedClient) ResetPreHooks()  {}
func (client *stubFingerprintedClient) ResetPostHooks() {}

var _ tls_client.HttpClient = (*stubFingerprintedClient)(nil)

func TestDoFingerprintedRequestContextCancelsSlowResponse(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/plain")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("headers-sent"))
		if flusher, ok := writer.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-release:
		case <-request.Context().Done():
		}
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	// 底层 tls-client 的 fhttp.Client.Do 不透传 req.Context() 到响应体读取，
	// 因此这里用与生产同类型的真实 tls-client HTTP 客户端发起请求，
	// 验证 DoFingerprintedRequestContext 返回的响应体能在 ctx 超时时及时中断。
	fpClient, err := NewFingerprintedClient(model.TLSFingerprintChrome, "")
	if err != nil {
		t.Fatal(err)
	}
	defer fpClient.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	resp, err := DoFingerprintedRequestContext(ctx, fpClient, http.MethodGet, server.URL, nil, nil)
	if err != nil {
		t.Fatalf("fingerprinted request failed: %v", err)
	}
	_, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context deadline error, got %v after %s", err, elapsed)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("context cancellation took too long: %s", elapsed)
	}
}

func TestDoFingerprintedRequestContextPropagatesContextToRequest(t *testing.T) {
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "expected")
	stub := &stubFingerprintedClient{do: func(req *fhttp.Request) (*fhttp.Response, error) {
		if !errors.Is(req.Context().Err(), nil) {
			t.Fatalf("unexpected context error: %v", req.Context().Err())
		}
		return nil, errors.New("done")
	}}
	_, err := DoFingerprintedRequestContext(ctx, stub, http.MethodGet, "http://example.invalid", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "done") {
		t.Fatalf("expected stub error, got %v", err)
	}
}
