package qqbot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/internal/cleanup"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type rejectImageRuntime struct {
	stubRunRuntime
	paths []string
}

func (s *rejectImageRuntime) StartConnectorRun(_ context.Context, _ string, input controlruntime.Input) (controlruntime.RunID, error) {
	for _, image := range input.Images {
		s.paths = append(s.paths, image.Path)
	}
	return "", errors.New("runtime busy")
}
func TestRejectedImagesReleaseAllDownloads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xe0}) }))
	defer server.Close()
	rt := &rejectImageRuntime{}
	c := New(rt)
	client := newAPIClient("local", "test", false)
	client.token, client.expiresAt = "local-token", time.Now().Add(time.Hour)
	client.http = &http.Client{Transport: reconnectTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	c.handleMessage(t.Context(), client, inboundMessage{chatKind: "c2c", chatID: "user", authorID: "user", msgID: "rejected", imageURLs: []string{server.URL, server.URL}})
	if len(rt.paths) != 2 {
		t.Fatalf("downloads=%v", rt.paths)
	}
	for _, path := range rt.paths {
		defer cleanup.Remove(path)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("rejected download retained: %s err=%v", path, err)
		}
	}
}

type busyImageWriter struct{ controlruntime.Runner }

func (busyImageWriter) BeginSubmission(ctx context.Context, _ string) (context.Context, func(), error) {
	return ctx, nil, protocol.ErrSessionWriteBusy
}

type observedImageRuntime struct {
	stubRunRuntime
	engine *controlruntime.Runtime
	id     controlruntime.RunID
}

func (r *observedImageRuntime) StartConnectorRun(ctx context.Context, _ string, input controlruntime.Input) (controlruntime.RunID, error) {
	r.started = append(r.started, input)
	id, err := r.engine.StartRun(ctx, input)
	r.id = id
	return id, err
}

func TestAsyncRejectedImagesReleaseConnectorDownloads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xe0}) }))
	defer server.Close()
	engine := controlruntime.New(busyImageWriter{}, controlruntime.ServiceGroups{Models: controlruntime.ModelsServices{ImageAttachmentsEnabled: func() bool { return true }}})
	defer testutil.Cleanup(t, engine.Close)
	rt := &observedImageRuntime{engine: engine}
	New(rt).handleMessage(t.Context(), nil, inboundMessage{chatKind: "c2c", chatID: "user", authorID: "user", msgID: "async-rejected", text: "看图", imageURLs: []string{server.URL}})
	if rt.id == "" || len(rt.started) != 1 || len(rt.started[0].Images) != 1 {
		t.Fatal("expected an admitted image submission")
	}
	path := rt.started[0].Images[0].Path
	t.Cleanup(func() { _ = os.Remove(path) })
	if err := engine.WaitRun(t.Context(), rt.id); err != nil {
		t.Fatal(err)
	}
	view, ok := engine.LookupRun(rt.id)
	if !ok || view.Status != controlruntime.RunFailed || !strings.Contains(view.Error, protocol.ErrSessionWriteBusy.Error()) {
		t.Fatalf("unexpected run: %+v", view)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("rejected download %s remains: %v", filepath.Base(path), err)
	}
}
