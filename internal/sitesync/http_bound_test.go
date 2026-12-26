package sitesync

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

func TestRequestJSONBoundsResponseBodyAndClosesIt(t *testing.T) {
	previous := maxSiteResponseBytes
	maxSiteResponseBytes = 1024
	t.Cleanup(func() { maxSiteResponseBytes = previous })

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`{"data":"` + strings.Repeat("x", 4096) + `"}`))
	}))
	defer server.Close()

	_, err := requestJSON(context.Background(), &model.Site{BaseURL: server.URL}, http.MethodGet, server.URL, nil, nil)
	if err == nil {
		t.Fatal("expected error when upstream body exceeds maxSiteResponseBytes")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected explicit size-limit error, got %v", err)
	}
}

func TestReadBoundedSiteResponseClosesBodyOnOversize(t *testing.T) {
	previous := maxSiteResponseBytes
	maxSiteResponseBytes = 16
	t.Cleanup(func() { maxSiteResponseBytes = previous })

	closed := false
	body := &trackingReadCloser{reader: strings.NewReader(strings.Repeat("a", 64)), closed: &closed}
	data, err := readBoundedSiteResponse(body)
	if err == nil || data != nil {
		t.Fatalf("expected explicit oversize error, got data=%v err=%v", data, err)
	}
	if !closed {
		t.Fatal("response body was not closed after oversize detection")
	}
}

type trackingReadCloser struct {
	reader io.Reader
	closed *bool
}

func (body *trackingReadCloser) Read(data []byte) (int, error) {
	return body.reader.Read(data)
}

func (body *trackingReadCloser) Close() error {
	*body.closed = true
	return nil
}

func TestRequestJSONRespectsContextForNonFingerprintedUpstream(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		select {
		case <-release:
		case <-request.Context().Done():
		}
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := requestJSON(ctx, &model.Site{BaseURL: server.URL}, http.MethodGet, server.URL, nil, nil)
	if err == nil {
		t.Fatal("expected context deadline error")
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("ctx cancellation took too long: %s", elapsed)
	}
}
